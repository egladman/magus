package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
)

// baselineAPIVersion is the only baseline file version proofread reads and writes.
const baselineAPIVersion = "proofread.baseline/v1alpha1"

// baseline is the file -baseline names: how many findings of each rule each
// file already has, which a run tolerates.
type baseline struct {
	APIVersion string `json:"api_version"`
	// Counts maps a file's path, then a rule's name, to the findings of that
	// rule in that file.
	Counts map[string]map[string]int `json:"counts"`
}

// applyBaseline skips the first N findings per file and rule in output order.
// Unlisted pairs have zero allowance. An empty path bypasses filtering.
//
// Pruning writes current counts and returns no findings. Only prune can create a
// missing baseline. Otherwise a missing file is an error and improvements leave
// ceilings unchanged.
func applyBaseline(path string, prune bool, out []finding) ([]finding, error) {
	if path == "" {
		if prune {
			return nil, errors.New("--prune needs --baseline")
		}

		return out, nil
	}

	if prune {
		if err := writeBaseline(path, baseline{APIVersion: baselineAPIVersion, Counts: countFindings(out)}); err != nil {
			return nil, err
		}

		return []finding{}, nil
	}

	b, err := readBaseline(path)
	if err != nil {
		return nil, err
	}

	seen := map[string]map[string]int{}
	excess := []finding{}

	for _, f := range out {
		file := findingPath(f)
		if seen[file] == nil {
			seen[file] = map[string]int{}
		}

		seen[file][f.Rule]++

		if seen[file][f.Rule] > b.Counts[file][f.Rule] {
			excess = append(excess, f)
		}
	}

	return excess, nil
}

// countFindings tallies out by file and rule.
func countFindings(out []finding) map[string]map[string]int {
	counts := map[string]map[string]int{}

	for _, f := range out {
		file := findingPath(f)
		if counts[file] == nil {
			counts[file] = map[string]int{}
		}

		counts[file][f.Rule]++
	}

	return counts
}

func readBaseline(path string) (baseline, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return baseline{}, fmt.Errorf("baseline %s does not exist: run with --prune to create it", path)
	}

	if err != nil {
		return baseline{}, fmt.Errorf("read baseline: %w", err)
	}

	var head struct {
		APIVersion string `json:"api_version"`
		Version    *int   `json:"version"`
	}

	if err := json.NewDecoder(bytes.NewReader(data)).Decode(&head); err != nil {
		return baseline{}, fmt.Errorf("read baseline %s: %w", path, err)
	}

	if head.Version != nil && head.APIVersion == "" {
		return baseline{}, fmt.Errorf("baseline %s is in the numeric version form: rewrite it with --baseline %s --prune", path, path)
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	var b baseline
	if err := dec.Decode(&b); err != nil {
		return baseline{}, fmt.Errorf("read baseline %s: %w", path, err)
	}

	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return baseline{}, fmt.Errorf("read baseline %s: data after the object", path)
	}

	if b.APIVersion != baselineAPIVersion {
		return baseline{}, fmt.Errorf("baseline %s is api_version %q, want %q", path, b.APIVersion, baselineAPIVersion)
	}

	return b, nil
}

// writeBaseline writes b to path, its files and rules in sorted order so a
// rewrite changes only the counts that moved.
func writeBaseline(path string, b baseline) error {
	if b.Counts == nil {
		b.Counts = map[string]map[string]int{}
	}

	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return fmt.Errorf("encode baseline: %w", err)
	}

	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write baseline: %w", err)
	}

	return nil
}
