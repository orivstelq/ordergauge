package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/orivstelq/ordergauge"
)

func verifyCounterexample(ctx context.Context, history ordergauge.History, path string, limits ordergauge.Limits, stdout io.Writer) (int, error) {
	data, err := readResult(path)
	if err != nil {
		return 64, err
	}
	var result ordergauge.Result
	if err := decodeResult(data, &result); err != nil {
		return 64, err
	}
	if result.Version != 1 || result.Verdict != ordergauge.Nonlinearizable ||
		result.Counterexample == nil || len(result.Counterexample.Operations) == 0 {
		return 64, errors.New("expected a version-one nonlinearizable result with a nonempty counterexample")
	}

	reduced := history
	reduced.Operations = result.Counterexample.Operations
	originals := make(map[string]ordergauge.Operation, len(history.Operations))
	for _, op := range history.Operations {
		originals[op.ID] = op
	}
	for _, op := range reduced.Operations {
		original, ok := originals[op.ID]
		// Compare the entire record, including the value behind the optional return pointer.
		if !ok || !reflect.DeepEqual(original, op) {
			return 1, fmt.Errorf("counterexample operation %q is missing, repeated or changed", op.ID)
		}
		delete(originals, op.ID)
	}

	// Removing a producer can itself create a violation. Decide both histories
	// independently, without relying on either reported failure prefix.
	limits.MinimizeAttempts = -1
	full, err := ordergauge.Check(ctx, history, nil, limits)
	if err != nil {
		return 64, err
	}
	subset, err := ordergauge.Check(ctx, reduced, nil, limits)
	if err != nil {
		return 64, err
	}
	if full.Verdict == ordergauge.Indeterminate {
		return writeVerification(stdout, 2, "indeterminate: original history: "+full.Reason)
	}
	if subset.Verdict == ordergauge.Indeterminate {
		return writeVerification(stdout, 2, "indeterminate: reduced history: "+subset.Reason)
	}
	if full.Verdict != ordergauge.Nonlinearizable {
		return 1, errors.New("original history is linearizable")
	}
	if subset.Verdict != ordergauge.Nonlinearizable {
		return 1, errors.New("reduced history is linearizable")
	}
	return writeVerification(stdout, 0, "Counterexample verified.")
}

func writeVerification(stdout io.Writer, status int, message string) (int, error) {
	if _, err := fmt.Fprintln(stdout, message); err != nil {
		return 74, err
	}
	return status, nil
}

func decodeResult(data []byte, result *ordergauge.Result) error {
	if !utf8.Valid(data) {
		return errors.New("result must be UTF-8")
	}
	if err := checkResultFields(json.NewDecoder(bytes.NewReader(data))); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(result); err != nil {
		return err
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return errors.New("expected exactly one result")
	}
	return nil
}

// The typed decoder accepts duplicate and case-insensitive names. Reject
// ambiguous records before comparing the decoded operations to the history.
func checkResultFields(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if token != json.Delim('{') && token != json.Delim('[') {
		return nil
	}
	seen := make(map[string]bool)
	for count := 0; decoder.More(); count++ {
		if token == json.Delim('{') {
			key, err := decoder.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok || seen[name] || strings.Trim(name, "abcdefghijklmnopqrstuvwxyz_") != "" {
				return fmt.Errorf("duplicate or invalid result field %q", name)
			}
			seen[name] = true
		} else if count == ordergauge.MaxOperations {
			return errors.New("result array exceeds operation limit")
		}
		if err := checkResultFields(decoder); err != nil {
			return err
		}
	}
	_, err = decoder.Token()
	return err
}
