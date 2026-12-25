package events

import (
	"fmt"

	"github.com/nibzard/ohya/internal/store"
)

func Derivers() []store.ParserDeriver {
	derivers := make([]store.ParserDeriver, len(parsers))
	for i, p := range parsers {
		derivers[i] = store.ParserDeriver{Agent: p.agent, OutputVersion: p.outputVersion, Derive: p.derive}
	}
	return derivers
}

func (p parser) derive(in store.DeriveInput) (store.Event, error) {
	res, err := p.parse([]byte(in.RawJSON+"\n"), in.SourceOffset, Options{
		SourceScope: in.SourceID, SourcePath: in.SourcePath, FirstNative: in.FirstNativeID,
		MaxRecordBytes: int64(len(in.RawJSON))})
	if err != nil {
		return store.Event{}, fmt.Errorf("events: re-derive %s: %w", p.agent, err)
	}
	if len(res.Events) != 1 {
		return store.Event{}, fmt.Errorf("events: re-derive %s: record at offset %d re-parsed into %d records, want 1",
			p.agent, in.SourceOffset, len(res.Events))
	}
	return res.Events[0], nil
}
