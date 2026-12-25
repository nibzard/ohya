package hubsync

import (
	"encoding/binary"
	"fmt"
	"io"

	"github.com/nibzard/ohya/internal/store"
	"github.com/nibzard/ohya/internal/workspace"
)

type Workspaces struct {
	DeviceID     string
	Agent        string
	Observations []workspace.Observation
}

type WorkspacesReply struct {
	Result  store.ObserveResult
	Pending []string
}

func readWorkspaces(fr *frameReader) (*Workspaces, error) {
	var w Workspaces
	var err error
	if w.DeviceID, err = fr.str16(maxDeviceIDLen, "device ID"); err != nil {
		return nil, err
	}
	if w.Agent, err = fr.str16(maxAgentLen, "agent name"); err != nil {
		return nil, err
	}
	count, err := fr.u16()
	if err != nil {
		return nil, err
	}
	if count > MaxWorkspaces {
		return nil, fmt.Errorf("%w: frame carries %d workspaces, want at most %d", ErrTooLarge, count, MaxWorkspaces)
	}
	w.Observations = make([]workspace.Observation, 0, count)
	for range count {
		var o workspace.Observation
		if o.Path, err = fr.str16(maxPathLen, "workspace path"); err != nil {
			return nil, err
		}
		repo, err := fr.bytes16(maxRepoLen, "repository")
		if err != nil {
			return nil, err
		}
		o.Repo = string(repo)
		w.Observations = append(w.Observations, o)
	}
	return &w, nil
}

func ReadWorkspacesReply(r io.Reader) (WorkspacesReply, *Error, error) {
	return readReply(r, markerPending, "workspaces reply", readPendingWorkspaces)
}

func readPendingWorkspaces(fr *frameReader) (WorkspacesReply, error) {
	var reply WorkspacesReply
	var counts [3]int
	for i := range counts {
		n, err := fr.i64()
		if err != nil {
			return WorkspacesReply{}, err
		}
		if n < 0 || n > MaxWorkspaces {
			return WorkspacesReply{}, fmt.Errorf("hubsync: workspace result count %d is out of range", n)
		}
		counts[i] = int(n)
	}
	reply.Result = store.ObserveResult{Applied: counts[0], Unchanged: counts[1], Ignored: counts[2]}
	count, err := fr.u16()
	if err != nil {
		return WorkspacesReply{}, err
	}
	if count > MaxWorkspaces {
		return WorkspacesReply{}, fmt.Errorf("%w: reply carries %d pending workspaces, want at most %d",
			ErrTooLarge, count, MaxWorkspaces)
	}
	for range count {
		path, err := fr.str16(maxPathLen, "workspace path")
		if err != nil {
			return WorkspacesReply{}, err
		}
		reply.Pending = append(reply.Pending, path)
	}
	return reply, nil
}

func WriteWorkspaces(w io.Writer, ws Workspaces) error {
	if err := checkFields("workspaces frame", []boundedField{
		{ws.DeviceID, maxDeviceIDLen, "device ID"},
		{ws.Agent, maxAgentLen, "agent name"},
	}); err != nil {
		return err
	}
	if len(ws.Observations) > MaxWorkspaces {
		return fmt.Errorf("%w: %d workspaces, want at most %d", ErrTooLarge, len(ws.Observations), MaxWorkspaces)
	}
	head := []byte{markerWorkspaces, ProtocolVersion}
	head = appendStr16(head, ws.DeviceID)
	head = appendStr16(head, ws.Agent)
	head = binary.BigEndian.AppendUint16(head, uint16(len(ws.Observations)))
	for _, o := range ws.Observations {
		if err := checkFields("workspace observation", []boundedField{{o.Path, maxPathLen, "path"}}); err != nil {
			return err
		}
		if len(o.Repo) > maxRepoLen {
			return fmt.Errorf("%w: repository length %d exceeds %d", ErrTooLarge, len(o.Repo), maxRepoLen)
		}
		head = appendStr16(head, o.Path)
		head = appendStr16(head, o.Repo)
	}
	return writeFrame(w, "workspaces", head)
}

func WriteWorkspacesReply(w io.Writer, r WorkspacesReply) error {
	if len(r.Pending) > MaxWorkspaces {
		return fmt.Errorf("%w: %d pending workspaces, want at most %d", ErrTooLarge, len(r.Pending), MaxWorkspaces)
	}
	head := []byte{markerPending, ProtocolVersion}
	for _, v := range []int{r.Result.Applied, r.Result.Unchanged, r.Result.Ignored} {
		head = binary.BigEndian.AppendUint64(head, uint64(v))
	}
	head = binary.BigEndian.AppendUint16(head, uint16(len(r.Pending)))
	for _, p := range r.Pending {
		if p == "" || len(p) > maxPathLen {
			return fmt.Errorf("%w: pending workspace path length %d is outside 1-%d", ErrTooLarge, len(p), maxPathLen)
		}
		head = appendStr16(head, p)
	}
	return writeFrame(w, "workspaces reply", head)
}
