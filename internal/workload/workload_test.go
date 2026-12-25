package workload

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestOperationsFollowFromTheSeed(t *testing.T) {
	if Generate(1, 2, 3).Payload == Generate(2, 2, 3).Payload {
		t.Error("the seed has no effect")
	}
	op := Generate(1<<63, 2, 3)
	if again, err := regenerate(op.ID); err != nil || again != op {
		t.Errorf("%+v from %s: %v", again, op.ID, err)
	}
}

func TestCommitOutcomes(t *testing.T) {
	for _, test := range []struct {
		err  error
		want Outcome
	}{
		{nil, Acknowledged},
		{pgx.ErrTxCommitRollback, Rejected},
		{&pgconn.PgError{Severity: "ERROR"}, Rejected},
		{&pgconn.PgError{Severity: "FATAL"}, Unknown},
		{&pgconn.PgError{Severity: "PANIC"}, Unknown},
		{io.ErrUnexpectedEOF, Unknown},
	} {
		if got := classify(test.err); got != test.want {
			t.Errorf("%v: %s, want %s", test.err, got, test.want)
		}
	}
}

func TestLedger(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger")
	ledger, err := OpenLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(ledger.Intend("a"), ledger.Record("a", Acknowledged), ledger.Intend("b"), ledger.Close()); err != nil {
		t.Fatal(err)
	}
	add := func(text string) {
		file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.WriteString(text); err != nil {
			t.Fatal(err)
		}
		_ = file.Close()
	}
	add(`{"id":"b","outc`) // the generator was killed
	got, err := ReadLedger(path)
	if err != nil || len(got) != 2 || got["a"] != Acknowledged || got["b"] != Unknown {
		t.Errorf("%v %v", got, err)
	}
	if ledger, err = OpenLedger(path); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(ledger.Intend("c"), ledger.Record("c", Rejected), ledger.Close()); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadLedger(path); err != nil || len(got) != 3 || got["a"] != Acknowledged || got["c"] != Rejected {
		t.Errorf("continued: %v %v", got, err)
	}
	add("{\n")
	if _, err := ReadLedger(path); err == nil {
		t.Error("a damaged line in the middle was accepted")
	}
}

func TestOnlyLocalServers(t *testing.T) {
	for _, url := range []string{
		"postgres://u:p@db.example.com/x", "postgres://u:p@10.0.0.1/x", "postgres://u:p@127.0.0.1,db.example.com/x", "host=/var/run/postgresql", "::bad",
	} {
		if _, err := Connect(t.Context(), url, ""); err == nil {
			t.Errorf("%s was accepted", url)
		}
	}
}

func TestReportOfNothingProvesNothing(t *testing.T) {
	if (Report{}).OK() {
		t.Error("an empty report is OK")
	}
	if !(Report{Acknowledged: 1}).OK() || (Report{Acknowledged: 1, Lost: []string{"x"}}).OK() {
		t.Error("wrong verdict")
	}
}
