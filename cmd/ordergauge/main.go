package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/orivstelq/ordergauge"
	"github.com/orivstelq/ordergauge/internal/report"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status, err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "ordergauge:", err)
	}
	os.Exit(status)
}

func help(output io.Writer) {
	fmt.Fprintln(output, "Usage: ordergauge check [flags] HISTORY | report [flags] HISTORY | replay HISTORY RESULT")
	fmt.Fprintln(output, "       ordergauge verify-counterexample [flags] HISTORY RESULT")
	fmt.Fprintln(output, "Use - for a history on stdin. Reports are written to stdout.")
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if len(args) == 0 {
		help(stderr)
		return 64, errors.New("choose check, report, replay or verify-counterexample")
	}
	switch args[0] {
	case "help", "-h", "--help":
		help(stdout)
		return 0, nil
	case "version", "--version":
		_, err := fmt.Fprintln(stdout, "ordergauge 0.1.0")
		return 0, err
	case "replay":
		if len(args) != 3 {
			return 64, errors.New("replay requires HISTORY and RESULT")
		}
		history, err := load(args[1], stdin)
		if err != nil {
			return 64, err
		}
		return replay(history, args[2], stdout)
	case "check", "report", "verify-counterexample":
	default:
		return 64, fmt.Errorf("unknown command %q", args[0])
	}
	limits := ordergauge.DefaultLimits()
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Uint64Var(&limits.Work, "work", limits.Work, "maximum modeled work units")
	flags.Uint64Var(&limits.MemoryBytes, "memory", limits.MemoryBytes, "estimated search memory limit in bytes")
	flags.DurationVar(&limits.Timeout, "timeout", limits.Timeout, "time limit per check, including any reduction")
	verify := args[0] == "verify-counterexample"
	if !verify {
		flags.IntVar(&limits.MinimizeAttempts, "minimize", limits.MinimizeAttempts, "maximum reduction checks (-1 disables)")
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, nil
		}
		return 64, err
	}
	if verify && flags.NArg() != 2 {
		return 64, errors.New("verify-counterexample requires HISTORY and RESULT")
	}
	if !verify && flags.NArg() != 1 {
		return 64, errors.New("expected one history path")
	}
	history, err := load(flags.Arg(0), stdin)
	if err != nil {
		return 64, err
	}
	if verify {
		return verifyCounterexample(ctx, history, flags.Arg(1), limits, stdout)
	}
	result, err := ordergauge.Check(ctx, history, nil, limits)
	if err != nil {
		return 64, err
	}
	if args[0] == "report" {
		if err := report.Write(stdout, history, result); err != nil {
			return 74, err
		}
		return 0, nil
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(result); err != nil {
		return 74, err
	}
	switch result.Verdict {
	case ordergauge.Nonlinearizable:
		return 1, nil
	case ordergauge.Indeterminate:
		return 2, nil
	default:
		return 0, nil
	}
}

func load(path string, stdin io.Reader) (ordergauge.History, error) {
	if path == "-" {
		return ordergauge.Decode(stdin)
	}
	file, err := os.Open(path)
	if err != nil {
		return ordergauge.History{}, err
	}
	defer file.Close()
	return ordergauge.Decode(file)
}

func readResult(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	const maxResultBytes = 8 << 20
	data, err := io.ReadAll(io.LimitReader(file, maxResultBytes+1))
	if len(data) > maxResultBytes {
		return nil, errors.New("result exceeds eight MiB")
	}
	return data, err
}

func replay(history ordergauge.History, path string, stdout io.Writer) (int, error) {
	data, err := readResult(path)
	if err != nil {
		return 64, err
	}
	var result ordergauge.Result
	if err := json.Unmarshal(data, &result); err != nil {
		return 64, err
	}
	if result.Version != 1 || result.Verdict != ordergauge.Linearizable {
		return 64, errors.New("replay requires a version-one linearizable result")
	}
	if err := ordergauge.VerifyWitness(history, nil, result.Witness); err != nil {
		return 1, err
	}
	if _, err := fmt.Fprintln(stdout, "Witness verified."); err != nil {
		return 74, err
	}
	return 0, nil
}
