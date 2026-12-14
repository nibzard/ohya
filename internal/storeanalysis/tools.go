package storeanalysis

import (
	"bufio"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

type digest = [32]byte

func hash(parts ...string) digest {
	h := sha256.New()
	for _, s := range parts {
		fmt.Fprintf(h, "%d:%s", len(s), s)
	}
	return digest(h.Sum(nil))
}

type blobs map[string]bool

func gitBlobs(ctx context.Context, repo string) (blobs, error) {
	if repo == "" {
		return nil, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", repo, "--no-replace-objects", "cat-file", "--batch-all-objects", "--batch-check=%(objecttype) %(objectname)")
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	b := blobs{}
	s := bufio.NewScanner(pipe)
	for s.Scan() {
		if id, ok := strings.CutPrefix(s.Text(), "blob "); ok {
			b[id] = true
			if len(b) > 1000000 {
				cancel()
				cmd.Wait()
				return nil, errors.New("more than one million Git blobs")
			}
		}
	}
	if err := cmd.Wait(); err != nil {
		return nil, errors.New("cannot enumerate local Git objects")
	}
	return b, s.Err()
}

func (b blobs) matches(content string) bool {
	if len(b) == 0 || content == "" {
		return false
	}
	v := []byte(fmt.Sprintf("blob %d\x00%s", len(content), content))
	a := sha1.Sum(v)
	c := sha256.Sum256(v)
	return b[hex.EncodeToString(a[:])] || b[hex.EncodeToString(c[:])]
}

type input struct {
	Command, Cmd, FilePath, Path string
	File                         string `json:"file_path"`
}
type block struct {
	Type, ID, Name string
	ToolID         string `json:"tool_use_id"`
	Input          input
}
type record struct {
	Payload struct {
		Type, Name, Arguments string
		ID                    string `json:"call_id"`
		Encrypted             string `json:"encrypted_content"`
	}
	Message       struct{ Content json.RawMessage }
	ToolUseResult struct {
		File   struct{ FilePath, Content string }
		Stdout string
	}
}
type target struct {
	kind string
	key  digest
}
type calls map[digest]target

func (c calls) identify(session, repo string, raw []byte) (target, string, string) {
	var r record
	if json.Unmarshal(raw, &r) != nil {
		return target{}, "", ""
	}
	register := func(id, name string, v input) {
		if id == "" {
			return
		}
		var kind, value string
		switch strings.ToLower(name) {
		case "read", "read_file":
			kind = "file"
			value = v.File
			if value == "" {
				value = v.Path
			}
			if value == "" {
				value = v.FilePath
			}
		case "bash", "exec_command", "shell_command", "shell":
			kind = "command"
			value = v.Cmd
			if value == "" {
				value = v.Command
			}
		}
		if value != "" {
			c[hash(session, id)] = target{kind, hash(repo, kind, value)}
		}
	}
	p := r.Payload
	if p.Type == "function_call" {
		var v input
		if json.Unmarshal([]byte(p.Arguments), &v) == nil {
			register(p.ID, p.Name, v)
		}
	}
	result := target{}
	if p.Type == "function_call_output" {
		result = c[hash(session, p.ID)]
	}
	var blocks []block
	if json.Unmarshal(r.Message.Content, &blocks) == nil {
		for _, b := range blocks {
			switch b.Type {
			case "tool_use":
				register(b.ID, b.Name, b.Input)
			case "tool_result":
				result = c[hash(session, b.ToolID)]
			}
		}
	}
	f := r.ToolUseResult.File
	if f.FilePath != "" {
		return target{"file", hash(repo, "file", f.FilePath)}, f.Content, p.Encrypted
	}
	return result, r.ToolUseResult.Stdout, p.Encrypted
}
