package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"time"
)

// Config says which server the agent looks after.
type Config struct {
	Log *slog.Logger
	// DataDir is the server's data directory. The copy is made beside it, so
	// its parent must be on the same file system and writable.
	DataDir string
	// StateDir is private to the agent and survives restarts.
	StateDir string
	// BinDir holds PostgreSQL's programs. Empty means they are on the PATH.
	BinDir string
	// Options are passed to the server at every start.
	Options string
}

// state is what must survive a restart.
type state struct {
	RunID string `json:"run_id"`
	Phase Phase  `json:"phase"`
	Error string `json:"error"`
	// Tokens is the highest token seen for each run, also for past ones, so
	// that a delayed command cannot start anything again.
	Tokens map[string]int64 `json:"tokens"`
}

// Agent looks after one PostgreSQL server. While it runs, nothing else may
// start or stop that server.
type Agent struct {
	Config
	log   *slog.Logger
	major int

	// mu guards everything below. It is held only briefly.
	mu      sync.Mutex
	state   state
	copied  int64
	total   int64
	cancel  context.CancelFunc
	working chan struct{} // closed when the current work has ended

	// base outlives requests: work goes on after its request was answered.
	base context.Context
}

// Names of the directories beside the data directory.
func (a *Agent) newDir() string     { return a.DataDir + ".dbshift-new" }
func (a *Agent) oldDir() string     { return a.DataDir + ".dbshift-original" }
func (a *Agent) discardDir() string { return a.DataDir + ".dbshift-discard" }

// Open loads the agent's state, finishes what a crash interrupted, and starts
// the server. Work stops when ctx ends.
func Open(ctx context.Context, cfg Config) (*Agent, error) {
	a := &Agent{Config: cfg, log: cfg.Log, base: ctx}
	if !filepath.IsAbs(cfg.DataDir) || !filepath.IsAbs(cfg.StateDir) {
		return nil, errors.New("the data and state directories must be absolute paths")
	}
	a.DataDir, a.StateDir = filepath.Clean(cfg.DataDir), filepath.Clean(cfg.StateDir)
	if err := os.MkdirAll(a.StateDir, 0o700); err != nil {
		return nil, err
	}
	var err error
	if a.major, err = a.programMajor(ctx); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(a.statePath())
	switch {
	case errors.Is(err, os.ErrNotExist):
		a.state = state{Phase: Idle}
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(raw, &a.state); err != nil {
			return nil, fmt.Errorf("read %s: %w", a.statePath(), err)
		}
	}
	if a.state.Tokens == nil {
		a.state.Tokens = map[string]int64{}
	}
	switch a.state.Phase {
	case Copying:
		a.log.Warn("a copy was interrupted", "run", a.state.RunID)
		a.state.Phase, a.state.Error = Failed, "The agent restarted during the copy."
		if err := a.save(); err != nil {
			return nil, err
		}
	case Swapping:
		a.begin(a.finishSwap)
		return a, nil
	case Discarding:
		a.begin(a.putBack)
		return a, nil
	}
	return a, a.startServer(ctx)
}

// Close stops work in progress and then the server.
func (a *Agent) Close(ctx context.Context) error {
	a.interrupt()
	return a.stopServer(ctx)
}

func (a *Agent) statePath() string { return filepath.Join(a.StateDir, "state.json") }

// save writes the state so that a power cut leaves the old or the new one.
func (a *Agent) save() error {
	raw, err := json.Marshal(a.state)
	if err != nil {
		return err
	}
	return writeFile(a.statePath(), raw)
}

func writeFile(path string, content []byte) error {
	temporary := path + ".tmp"
	file, err := os.OpenFile(temporary, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(content)
	if err = errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// begin runs work in the background. The caller holds mu, or is Open.
func (a *Agent) begin(work func(context.Context) error) {
	ctx, cancel := context.WithCancel(a.base)
	done := make(chan struct{})
	a.cancel, a.working = cancel, done
	go func() {
		defer close(done)
		defer cancel()
		for {
			err := work(ctx)
			if err == nil || ctx.Err() != nil {
				return
			}
			// Copies report their own failure. What is left are swaps, which
			// must not stop halfway: nothing else can bring the server back.
			a.log.Error("will try again", "error", err)
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
			}
		}
	}()
}

// interrupt stops the current work and waits for it.
func (a *Agent) interrupt() {
	a.mu.Lock()
	cancel, working := a.cancel, a.working
	a.mu.Unlock()
	if cancel != nil {
		cancel()
		<-working
	}
}

func (a *Agent) busy() bool {
	if a.working == nil {
		return false
	}
	select {
	case <-a.working:
		return false
	default:
		return true
	}
}

// Status reports on the server and the current run.
func (a *Agent) Status(ctx context.Context) (Status, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.status(ctx)
}

func (a *Agent) status(ctx context.Context) (Status, error) {
	s := Status{
		Major: a.major, RunID: a.state.RunID, Phase: a.state.Phase, Error: a.state.Error,
		CopiedBytes: a.copied, TotalBytes: a.total,
	}
	var disk syscall.Statfs_t
	if err := syscall.Statfs(filepath.Dir(a.DataDir), &disk); err != nil {
		return s, err
	}
	s.FreeBytes = int64(disk.Bavail) * int64(disk.Bsize)
	// Without what only root may use, so that both numbers fit together.
	s.DiskBytes = int64(disk.Blocks-disk.Bfree+disk.Bavail) * int64(disk.Bsize)
	if a.state.Phase == Swapping || a.state.Phase == Discarding {
		// The data directory may be missing for a moment.
		return s, nil
	}
	var err error
	if s.SystemIdentifier, err = a.systemIdentifier(ctx, a.DataDir); err != nil {
		return s, err
	}
	s.Running = a.serverRunning(ctx)
	s.Problem, err = a.immovable()
	return s, err
}

// immovable explains why the data directory cannot be replaced, or returns "".
func (a *Agent) immovable() (string, error) {
	parent := filepath.Dir(a.DataDir)
	var inside, outside syscall.Stat_t
	if err := syscall.Lstat(a.DataDir, &inside); err != nil {
		return "", err
	}
	if err := syscall.Stat(parent, &outside); err != nil {
		return "", err
	}
	if inside.Mode&syscall.S_IFMT != syscall.S_IFDIR || inside.Dev != outside.Dev {
		return "The target's data directory is a mount point or a link, so it cannot be replaced. Move it one level below the mount point.", nil
	}
	const writable = 2 | 1 // W_OK and X_OK
	if syscall.Access(parent, writable) != nil {
		return "The agent may not write to the directory that holds the target's data directory.", nil
	}
	if a.state.Phase == Idle {
		if found, err := exists(a.oldDir()); err != nil || found {
			return "An earlier original of the target is still stored beside its data directory. Move it away first.", err
		}
	}
	return "", nil
}

var (
	runID    = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	slotName = regexp.MustCompile(`^[a-z0-9_]{1,63}$`)
)

// admit applies the rules that every command obeys. The caller holds mu.
func (a *Agent) admit(run string, token int64) error {
	switch {
	case !runID.MatchString(run) || token < 1:
		return refuse("The run or its token is not valid.")
	case token < a.state.Tokens[run]:
		return refuse("This command comes from a worker that was replaced.")
	case a.state.Phase != Idle && a.state.RunID != run:
		return refuse("The agent is still busy with run " + a.state.RunID + ".")
	}
	return nil
}

// Copy starts replacing the server with a copy of the source.
func (a *Agent) Copy(ctx context.Context, r CopyRequest) (Status, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.admit(r.RunID, r.Token); err != nil {
		return Status{}, err
	}
	switch a.state.Phase {
	case Copying, Swapping, Standby:
		// The same run asks again, perhaps through another worker.
		a.state.Tokens[r.RunID] = r.Token
		if err := a.save(); err != nil {
			return Status{}, err
		}
		return a.status(ctx)
	case Discarding:
		return Status{}, refuse("The agent is putting the original server back.")
	}
	status, err := a.status(ctx)
	if err != nil {
		return Status{}, err
	}
	switch {
	case status.Problem != "":
		return Status{}, refuse(status.Problem)
	case status.SystemIdentifier != r.TargetSystem:
		return Status{}, refuse("The server on the target is not the one that was approved.")
	case r.SourceMajor != a.major:
		return Status{}, refuse(fmt.Sprintf("The source runs PostgreSQL %d, but the target has version %d.", r.SourceMajor, a.major))
	case !slotName.MatchString(r.Slot):
		return Status{}, refuse("The replication slot name is not valid.")
	}
	connection, err := a.prepareSource(r)
	if err != nil {
		return Status{}, err
	}
	a.state.RunID, a.state.Phase, a.state.Error = r.RunID, Copying, ""
	a.state.Tokens[r.RunID] = r.Token
	a.copied, a.total = 0, 0
	if err := a.save(); err != nil {
		return Status{}, err
	}
	a.log.Info("copy begins", "run", r.RunID, "source", fmt.Sprintf("%s:%d", r.Source.Host, r.Source.Port))
	a.begin(func(ctx context.Context) error { return a.copy(ctx, r, connection) })
	return a.status(ctx)
}

// Discard starts removing the copy and putting the original server back.
func (a *Agent) Discard(ctx context.Context, r DiscardRequest) (Status, error) {
	a.mu.Lock()
	err := a.admit(r.RunID, r.Token)
	if err == nil {
		// From here on, the workers that came before cannot begin a copy.
		a.state.Tokens[r.RunID] = r.Token
		err = a.save()
	}
	begun := a.state.RunID == r.RunID && a.state.Phase != Idle && a.state.Phase != Discarding
	a.mu.Unlock()
	if err != nil {
		return Status{}, err
	}
	if begun {
		a.interrupt()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if begun && !a.busy() && a.state.RunID == r.RunID && a.state.Phase != Idle && a.state.Phase != Discarding {
		a.state.Phase, a.state.Error = Discarding, ""
		if err := a.save(); err != nil {
			return Status{}, err
		}
		a.log.Info("putting the original server back", "run", r.RunID)
		a.begin(a.putBack)
	}
	return a.status(ctx)
}

// enter records a new phase.
func (a *Agent) enter(phase Phase, problem string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state.Phase, a.state.Error = phase, problem
	return a.save()
}
