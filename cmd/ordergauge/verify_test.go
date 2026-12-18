package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/orivstelq/ordergauge"
)

func resultFile(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "result.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func verificationOutput(t *testing.T, stdout *bytes.Buffer) counterexampleVerification {
	t.Helper()
	var result counterexampleVerification
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("invalid verification JSON %q: %v", stdout.String(), err)
	}
	return result
}

func TestVerifyFIFO(t *testing.T) {
	const history = "../../examples/queue-stale-empty.json"
	var report bytes.Buffer
	if status, err := run(t.Context(), []string{"check", history}, nil, &report, io.Discard); status != 1 || err != nil {
		t.Fatalf("check: status %d, %v", status, err)
	}
	path := resultFile(t, report.Bytes())
	for _, trial := range []struct {
		flags  []string
		status int
		result string
		reason string
	}{
		{nil, 0, "verified", ""},
		{[]string{"-work", "1"}, 2, "indeterminate", "work_budget"},
		{[]string{"-memory", "1"}, 2, "indeterminate", "memory_budget"},
	} {
		var stdout bytes.Buffer
		args := append([]string{"verify-counterexample"}, trial.flags...)
		status, err := run(t.Context(), append(args, history, path), nil, &stdout, io.Discard)
		if status != trial.status || err != nil {
			t.Fatalf("%v: status %d, %v, output %q", args, status, err, stdout.String())
		}
		result := verificationOutput(t, &stdout)
		if result.Status != trial.result || result.Original.Reason != trial.reason {
			t.Fatalf("unexpected verification: %+v", result)
		}
		if status == 0 && (result.Original.Verdict != ordergauge.Nonlinearizable ||
			result.Reduced.Verdict != ordergauge.Nonlinearizable) {
			t.Fatalf("expected two violations: %+v", result)
		}
	}

	var result ordergauge.Result
	if err := json.Unmarshal(report.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	ops := result.Counterexample.Operations
	for _, trial := range []struct {
		name string
		edit func(*ordergauge.Operation)
	}{
		{"id", func(op *ordergauge.Operation) { op.ID = "unknown" }},
		{"client", func(op *ordergauge.Operation) { op.Client = "other" }},
		{"key", func(op *ordergauge.Operation) { op.Key = "other" }},
		{"method", func(op *ordergauge.Operation) { op.Method = "dequeue" }},
		{"call", func(op *ordergauge.Operation) { op.Call++ }},
		{"return", func(op *ordergauge.Operation) {
			later := *op.Return + 1
			op.Return = &later
		}},
		{"input", func(op *ordergauge.Operation) { op.Input = ordergauge.String("blue") }},
		{"output", func(op *ordergauge.Operation) { op.Output = ordergauge.Boolean(false) }},
		{"pending", func(op *ordergauge.Operation) { op.Return, op.Output = nil, "" }},
		{"repeated", func(op *ordergauge.Operation) { *op = ops[1] }},
	} {
		t.Run(trial.name, func(t *testing.T) {
			changed := slices.Clone(ops)
			trial.edit(&changed[0])
			result.Counterexample.Operations = changed
			data, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			args := []string{"verify-counterexample", history, resultFile(t, data)}
			status, err := run(t.Context(), args, nil, io.Discard, io.Discard)
			if status != 1 || err == nil || !strings.Contains(err.Error(), "counterexample operation") {
				t.Fatalf("status %d, %v", status, err)
			}
		})
	}
}

func TestVerifyBothHistories(t *testing.T) {
	const bad = `{"id":"bad","client":"a","method":"read","call":1,"return":2,"output":7}`
	const good = `{"id":"good","client":"a","method":"read","call":3,"return":4,"output":null}`
	const write = `{"id":"write","client":"a","method":"write","call":3,"return":4,"input":7,"output":true}`
	const read = `{"id":"read","client":"a","method":"read","call":5,"return":6,"output":7}`
	const pending = `{"id":"pending","client":"b","method":"write","call":7,"input":7}`
	for _, trial := range []struct {
		name, original, reduced string
		flags                   []string
		status                  int
		result                  string
		check                   string
	}{
		{"removed producer", write + "," + read, read, nil, 1, "unconfirmed", "original"},
		{"legal subset", bad + "," + good, good, nil, 1, "unconfirmed", "reduced"},
		{"pending and reordered", bad + "," + pending, pending + "," + bad, nil, 0, "verified", ""},
		{"reduced budget", bad + "," + good + "," + read, good + "," + read, []string{"-work", "2"}, 2, "indeterminate", "reduced"},
		{"independent budgets", bad + "," + good + "," + read, good + "," + read, []string{"-work", "4"}, 0, "verified", ""},
	} {
		t.Run(trial.name, func(t *testing.T) {
			history := `{"version":1,"model":"register","operations":[` + trial.original + `]}`
			claim := `{"version":1,"verdict":"nonlinearizable","counterexample":{"operations":[` + trial.reduced + `]}}`
			args := append([]string{"verify-counterexample"}, trial.flags...)
			var stdout bytes.Buffer
			status, err := run(t.Context(), append(args, "-", resultFile(t, []byte(claim))), strings.NewReader(history), &stdout, io.Discard)
			if status != trial.status || err != nil {
				t.Fatalf("status %d, %v", status, err)
			}
			result := verificationOutput(t, &stdout)
			if result.Status != trial.result {
				t.Fatalf("got %+v, want %q", result, trial.result)
			}
			check := result.Original
			if trial.check == "reduced" {
				check = result.Reduced
			}
			if status == 1 && check.Verdict != ordergauge.Linearizable {
				t.Fatalf("expected %s to be linearizable: %+v", trial.check, result)
			}
			if status == 2 && (check.Verdict != ordergauge.Indeterminate || check.Reason != "work_budget") {
				t.Fatalf("expected %s to hit the work budget: %+v", trial.check, result)
			}
		})
	}
}

func TestVerifyMapPartition(t *testing.T) {
	const operation = `{"id":"read","client":"a","key":"mode","method":"get","call":1,"return":2,"output":"active"}`
	const history = `{"version":1,"model":"map","operations":[` + operation + `]}`
	for _, trial := range []struct {
		partition string
		status    int
	}{
		{"mode", 0},
		{"other", 64},
	} {
		claim := `{"version":1,"verdict":"nonlinearizable","counterexample":{"partition":"` +
			trial.partition + `","operations":[` + operation + `]}}`
		args := []string{"verify-counterexample", "-", resultFile(t, []byte(claim))}
		status, err := run(t.Context(), args, strings.NewReader(history), io.Discard, io.Discard)
		if status != trial.status || (err != nil) != (trial.status == 64) {
			t.Fatalf("partition %q: status %d, %v", trial.partition, status, err)
		}
	}
}

func TestVerifyPresentNullMustMatch(t *testing.T) {
	const read = `{"id":"read","client":"a","method":"read","call":1,"return":2,"output":7`
	const history = `{"version":1,"model":"register","operations":[` + read + `}]}`
	const claim = `{"version":1,"verdict":"nonlinearizable","counterexample":{"operations":[` + read + `,"input":null}]}}`
	args := []string{"verify-counterexample", "-", resultFile(t, []byte(claim))}
	status, err := run(t.Context(), args, strings.NewReader(history), io.Discard, io.Discard)
	if status != 1 || err == nil || !strings.Contains(err.Error(), "counterexample operation") {
		t.Fatalf("status %d, %v", status, err)
	}
}

func TestVerifyInvalidResult(t *testing.T) {
	const prefix = `{"version":1,"verdict":"nonlinearizable","counterexample":{"operations":[`
	for _, data := range []string{
		`{"version":2,"verdict":"nonlinearizable","counterexample":{"operations":[{}]}}`,
		`{"version":1,"verdict":"linearizable"}`,
		`{"version":1,"verdict":"indeterminate","counterexample":{"operations":[{}]}}`,
		`{"version":1,"verdict":"nonlinearizable"}`,
		prefix + `]}}`,
		prefix + `{"id":"a","id":"b"}]}}`,
		prefix + `{"ID":"a"}]}}`,
		prefix + `{"extra":1}]}}`,
		prefix + `{}]}} {}`,
		prefix + strings.Repeat("{},", ordergauge.MaxOperations) + `{}]}}`,
	} {
		args := []string{"verify-counterexample", "../../examples/queue-stale-empty.json", resultFile(t, []byte(data))}
		status, err := run(t.Context(), args, nil, io.Discard, io.Discard)
		if status != 64 || err == nil {
			t.Fatalf("%s: status %d, %v", data, status, err)
		}
	}
}
