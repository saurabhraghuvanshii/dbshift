// Command workload writes to a lab database and checks later that no
// acknowledged write was lost. It works only with servers on this machine.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/workload"
)

const usage = "usage: workload <run|check> [flags]"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	path := flags.String("ledger", "workload.jsonl", "file that records every outcome")
	source := os.Getenv("DBSHIFT_WORKLOAD_SOURCE_URL")
	switch args[0] {
	case "run":
		o := workload.Options{URL: source}
		flags.Uint64Var(&o.Seed, "seed", uint64(time.Now().Unix()), "the same seed gives the same operations")
		flags.IntVar(&o.Writers, "writers", 4, "concurrent connections")
		flags.IntVar(&o.Operations, "operations", 0, "operations per writer; 0 means until the time is up")
		flags.DurationVar(&o.Pause, "pause", 5*time.Millisecond, "wait between a writer's operations")
		duration := flags.Duration("duration", 30*time.Second, "how long to write")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		earlier, err := workload.ReadLedger(*path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if _, used := earlier[workload.Generate(o.Seed, 0, 0).ID]; used {
			return fmt.Errorf("seed %d is already in the ledger; choose another one", o.Seed)
		}
		ledger, err := workload.OpenLedger(*path)
		if err != nil {
			return err
		}
		fmt.Printf("Writing with seed %d for up to %s. Ledger: %s\n", o.Seed, *duration, *path)
		limited, cancel := context.WithTimeout(ctx, *duration)
		defer cancel()
		if err := errors.Join(workload.Run(limited, o, ledger), ledger.Close()); err != nil {
			return err
		}
		outcomes, err := workload.ReadLedger(*path)
		if err != nil {
			return err
		}
		counts := map[workload.Outcome]int{}
		for _, outcome := range outcomes {
			counts[outcome]++
		}
		fmt.Printf("The ledger now holds %d acknowledged, %d rejected and %d unknown writes\n",
			counts[workload.Acknowledged], counts[workload.Rejected], counts[workload.Unknown])
		return nil
	case "check":
		wait := flags.Duration("wait", time.Minute, "how long to wait for the target to catch up")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		outcomes, err := workload.ReadLedger(*path)
		if err != nil {
			return err
		}
		return check(ctx, source, os.Getenv("DBSHIFT_WORKLOAD_TARGET_URL"), outcomes, *wait)
	}
	return errors.New(usage)
}

func check(ctx context.Context, source, target string, outcomes map[string]workload.Outcome, wait time.Duration) error {
	from, err := workload.Connect(ctx, source, workload.Database)
	if err != nil {
		return fmt.Errorf("source: %w", err)
	}
	defer func() { _ = from.Close(context.WithoutCancel(ctx)) }()
	to, err := workload.Connect(ctx, target, workload.Database)
	if err != nil {
		return fmt.Errorf("target: %w", err)
	}
	defer func() { _ = to.Close(context.WithoutCancel(ctx)) }()
	waiting, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if err := workload.WaitForReplay(waiting, from, to); err != nil {
		return err
	}
	report, err := workload.Check(ctx, to, outcomes)
	if err != nil {
		return err
	}
	out := json.NewEncoder(os.Stdout)
	out.SetIndent("", "  ")
	if err := out.Encode(report); err != nil {
		return err
	}
	if !report.OK() {
		return errors.New("the target does NOT hold exactly what was acknowledged")
	}
	fmt.Println("Every acknowledged write is on the target")
	return nil
}
