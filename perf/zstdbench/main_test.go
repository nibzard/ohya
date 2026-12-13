package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestBenchConfigRefusesAMeasureHalfWithoutBlocks(t *testing.T) {
	done := make(chan error, 1)
	go func() {
		_, err := benchConfig(config{"empty", 64 << 10, false}, nil, nil, 0.001)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "no block") {
			t.Fatalf("want an error that names the empty measure half, got %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("benchConfig did not return without a block")
	}
}

func TestBenchConfigMeasuresBlocks(t *testing.T) {
	const recordBytes = 20 << 10
	records := make([][]byte, 20)
	for i := range records {
		records[i] = bytes.Repeat([]byte{byte(i + 1)}, recordBytes)
	}
	r, err := benchConfig(config{"64 KB block, no dictionary", 64 << 10, false}, nil, records, 0.001)
	if err != nil {
		t.Fatal(err)
	}
	raw := int64(len(records) * recordBytes)
	if r.blocks < 1 || r.rawByte < raw || r.passes < 3 || r.decNs <= 0 || r.compByt <= 0 {
		t.Fatalf("result = %+v; want blocks over all %d bytes and at least 3 timed passes", r, raw)
	}
}
