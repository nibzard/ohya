package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

func inspected(component string, err error, ready bool) Result {
	result := Result{Component: component, Status: "ready"}
	if err != nil {
		result.Status = "failed"
		result.Detail = err.Error()
	} else if !ready {
		result.Status = "changed"
		result.Detail = "owned configuration is missing, edited, or awaiting repair"
	}
	return result
}

func inspectService(ctx context.Context, kind ServiceKind, r fileReceipt, run func(context.Context, []string) error) Result {
	raw, readErr := readRegular(r.Path)
	result := inspected(kind.Component, readErr, bytes.Equal(raw, r.Content))
	if result.Status == "ready" {
		s, err := kind.installed("/", r)
		if err == nil {
			err = run(ctx, s.Check)
		}
		if err != nil {
			result.Status = "failed"
			result.Detail = err.Error()
		}
	}
	return result
}

func inspectFile(component, receiptPath string) (Result, bool) {
	r, err := loadFileReceipt(receiptPath)
	if os.IsNotExist(err) {
		return Result{}, false
	}
	var current []byte
	if err == nil {
		current, err = readRegular(r.Path)
	}
	return inspected(component, err, bytes.Equal(current, r.Content)), true
}

func Inspect(ctx context.Context, state string, run func(context.Context, []string) error) ([]Result, error) {
	if run == nil {
		run = RunServiceCommand
	}
	var results []Result
	for _, kind := range serviceKinds {
		if r, err := loadFileReceipt(kind.receiptPath(state)); err == nil {
			results = append(results, inspectService(ctx, kind, r, run))
		} else if !os.IsNotExist(err) {
			results = append(results, inspected(kind.Component, err, false))
		}
	}
	for _, name := range []string{"claude", "codex", "pi", "agy"} {
		path := filepath.Join(state, "setup", "clients", name+".json")
		raw, err := readRegular(path)
		if os.IsNotExist(err) {
			continue
		}
		ready := false
		if err == nil && name == "codex" {
			var r tomlReceipt
			err = json.Unmarshal(raw, &r)
			if err == nil {
				var current []byte
				current, err = readRegular(r.Path)
				if err == nil {
					_, err = ownedTOML(current, r)
					ready = err == nil && bytes.Contains(current, []byte(r.Block))
				}
			}
		} else if err == nil {
			var r entryReceipt
			err = json.Unmarshal(raw, &r)
			if err == nil {
				var children map[string]json.RawMessage
				_, children, _, err = readEntry(r.Entry)
				ready = err == nil && sameJSON(children[r.Entry.Name], r.Entry.Value)
			}
		}
		results = append(results, inspected(name, err, ready))
	}
	for _, name := range []string{"claude", "codex", "pi", "agy"} {
		if result, ok := inspectFile("skill:"+name, filepath.Join(state, "setup", "skills", name+".json")); ok {
			results = append(results, result)
		}
	}
	for _, name := range []string{"pi-extension.json", "pi-bridge-receipt.json"} {
		if result, ok := inspectFile(name, filepath.Join(state, "setup", name)); ok {
			results = append(results, result)
		}
	}
	profiles, err := filepath.Glob(filepath.Join(state, "setup", "profiles", "*.json"))
	if err != nil {
		return nil, err
	}
	for _, path := range profiles {
		raw, err := readRegular(path)
		var r profileReceipt
		if err == nil {
			err = json.Unmarshal(raw, &r)
		}
		var current []byte
		if err == nil {
			current, err = readRegular(r.Path)
		}
		ready := false
		if err == nil {
			if r.WholeFile {
				ready = bytes.Equal(current, r.Content)
			} else {
				ready = bytes.Contains(current, r.Content)
			}
		}
		results = append(results, inspected("path:"+filepath.Base(r.Path), err, ready))
	}
	if err := ctx.Err(); err != nil {
		return results, fmt.Errorf("inspect setup: %w", err)
	}
	return results, nil
}
