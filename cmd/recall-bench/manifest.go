package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/nibzard/ohya/internal/store"
)

type manifest struct {
	StartedAt                string               `json:"started_at"`
	HarnessCommit            string               `json:"harness_commit,omitempty"`
	HarnessDirty             bool                 `json:"harness_dirty,omitempty"`
	OhyaBinary               string               `json:"ohya_binary"`
	OhyaVersion              string               `json:"ohya_version,omitempty"`
	Model                    string               `json:"model,omitempty"`
	Arms                     []string             `json:"arms,omitempty"`
	HubDB                    string               `json:"hub_db"`
	LocalDeviceID            string               `json:"local_device_id,omitempty"`
	HubSessions              int                  `json:"hub_sessions"`
	HubEvents                int64                `json:"hub_events,omitempty"`
	HubParserRows            []manifestParserRows `json:"hub_parser_rows,omitempty"`
	HubSessionsWithoutPrompt []manifestAgentCount `json:"hub_sessions_without_first_prompt,omitempty"`
	CanarySeed               int64                `json:"canary_seed,omitempty"`
	Repeats                  int                  `json:"repeats"`
	Timeout                  string               `json:"timeout"`
	Roots                    []string             `json:"roots"`
	Questions                []manifestQuestion   `json:"questions"`
}

type manifestParserRows struct {
	Agent         string `json:"agent"`
	ParserVersion int    `json:"parser_version"`
	Events        int64  `json:"events"`
	Sources       int64  `json:"sources"`
}

type manifestAgentCount struct {
	Agent    string `json:"agent"`
	Sessions int64  `json:"sessions"`
}

const hubParserRowsQuery = `SELECT s.agent, e.parser_version, count(*), count(DISTINCT e.source_id)
	FROM sources s JOIN events e ON e.source_id = s.id
	GROUP BY s.agent, e.parser_version
	ORDER BY s.agent, e.parser_version`

const hubSessionsWithoutPromptQuery = `SELECT agent, count(*) FROM sessions
	WHERE first_prompt IS NULL AND native_id NOT GLOB ` + store.SyntheticNativeIDGLOB + `
	GROUP BY agent ORDER BY agent`

type manifestQuestion struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

func questionsSnapshotPath(outDir string) string {
	return filepath.Join(outDir, "questions-used.json")
}

func manifestPath(outDir string) string {
	return filepath.Join(outDir, "manifest.json")
}

func writeManifestFor(ctx context.Context, opts benchOptions, ohya string, res *resolver, questions []Question, paths []string) error {
	m := manifest{
		StartedAt:     time.Now().UTC().Format(time.RFC3339),
		OhyaBinary:    ohya,
		Model:         opts.model,
		Arms:          selectedArms(opts.arms),
		HubDB:         opts.hubDB,
		LocalDeviceID: opts.localDevice,
		Repeats:       opts.repeats,
		Timeout:       opts.timeout.String(),
		Roots:         opts.roots,
	}
	m.HarnessCommit, m.HarnessDirty = harnessIdentity()
	m.OhyaVersion = commandOutput(ohya, "version")
	if rows, err := res.Query(ctx, "SELECT count(*), coalesce(sum(event_count), 0) FROM sessions"); err == nil && len(rows) == 1 && len(rows[0]) >= 2 {
		if n, ok := rows[0][0].(float64); ok {
			m.HubSessions = int(n)
		}
		if n, ok := rows[0][1].(float64); ok {
			m.HubEvents = int64(n)
		}
	}
	m.HubParserRows, m.HubSessionsWithoutPrompt = hubParserState(ctx, opts.hubDB)
	m.CanarySeed = canarySeedOf(opts.out)
	for _, p := range paths {
		sum, err := fileSHA256(p)
		if err != nil {
			return err
		}
		m.Questions = append(m.Questions, manifestQuestion{Path: p, SHA256: sum})
	}
	if err := writeJSON(manifestPath(opts.out), m); err != nil {
		return err
	}
	return writeJSON(questionsSnapshotPath(opts.out), questions)
}

func hubParserState(ctx context.Context, database string) (rows []manifestParserRows, prompts []manifestAgentCount) {
	hub, err := store.OpenReadOnly(database)
	if err != nil {
		return nil, nil
	}
	defer hub.Close()
	reader, err := hub.Reader()
	if err != nil {
		return nil, nil
	}
	defer reader.Close()
	if _, err := reader.ExecContext(ctx, `BEGIN`); err != nil {
		return nil, nil
	}
	defer reader.ExecContext(context.Background(), `ROLLBACK`)
	if rows, err = parserRowsOf(ctx, reader); err != nil {
		return nil, nil
	}
	if prompts, err = agentCountsOf(ctx, reader); err != nil {
		return nil, nil
	}
	return rows, prompts
}

func parserRowsOf(ctx context.Context, reader *sql.DB) ([]manifestParserRows, error) {
	result, err := reader.QueryContext(ctx, hubParserRowsQuery)
	if err != nil {
		return nil, err
	}
	defer result.Close()
	var out []manifestParserRows
	for result.Next() {
		var r manifestParserRows
		if err := result.Scan(&r.Agent, &r.ParserVersion, &r.Events, &r.Sources); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, result.Err()
}

func agentCountsOf(ctx context.Context, reader *sql.DB) ([]manifestAgentCount, error) {
	result, err := reader.QueryContext(ctx, hubSessionsWithoutPromptQuery)
	if err != nil {
		return nil, err
	}
	defer result.Close()
	var out []manifestAgentCount
	for result.Next() {
		var c manifestAgentCount
		if err := result.Scan(&c.Agent, &c.Sessions); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, result.Err()
}

func harnessIdentity() (commit string, dirty bool) {
	out, err := exec.Command("git", "rev-parse", "--short", "HEAD").Output()
	if err != nil {
		return "", false
	}
	commit = strings.TrimSpace(string(out))
	if st, err := exec.Command("git", "status", "--porcelain").Output(); err == nil {
		dirty = strings.TrimSpace(string(st)) != ""
	}
	return commit, dirty
}

func commandOutput(name string, args ...string) string {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return ""
	}
	return strings.Join(strings.Fields(strings.TrimSpace(string(out))), " ")
}

func canarySeedOf(outDir string) int64 {
	data, err := os.ReadFile(filepath.Join(outDir, "canary-facts.json"))
	if err != nil {
		return 0
	}
	var facts struct {
		Seed int64 `json:"seed"`
	}
	json.Unmarshal(data, &facts)
	return facts.Seed
}

func fileSHA256(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func readManifest(outDir string) (manifest, bool) {
	data, err := os.ReadFile(manifestPath(outDir))
	if err != nil {
		return manifest{}, false
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return manifest{}, false
	}
	return m, true
}

func loadQuestionsForRun(outDir string, extraPaths []string) ([]Question, error) {
	if _, err := os.Stat(questionsSnapshotPath(outDir)); err == nil {
		return loadQuestions([]string{questionsSnapshotPath(outDir)})
	}
	var paths []string
	paths = append(paths, extraPaths...)
	if _, err := os.Stat(canaryQuestionsPath(outDir)); err == nil {
		paths = append(paths, canaryQuestionsPath(outDir))
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("%s has no questions-used.json snapshot; pass -questions explicitly", outDir)
	}
	return loadQuestions(paths)
}

func loadRecords(outDir string) ([]runRecord, int, error) {
	traces, unfinished, err := traceDirsOf(outDir)
	if err != nil {
		return nil, 0, err
	}
	var records []runRecord
	for _, dir := range traces {
		data, err := os.ReadFile(filepath.Join(dir, "meta.json"))
		if err != nil {
			return nil, 0, err
		}
		var rec runRecord
		if err := json.Unmarshal(data, &rec); err != nil {
			return nil, 0, fmt.Errorf("%s: %w", filepath.Join(dir, "meta.json"), err)
		}
		records = append(records, rec)
	}
	return records, unfinished, nil
}

func traceDirsOf(outDir string) (dirs []string, unfinished int, err error) {
	runsDir := filepath.Join(outDir, "runs")
	armDirs, err := os.ReadDir(runsDir)
	if err != nil {
		return nil, 0, fmt.Errorf("read %s: %w", runsDir, err)
	}
	for _, armDir := range armDirs {
		if !armDir.IsDir() {
			continue
		}
		qDirs, err := os.ReadDir(filepath.Join(runsDir, armDir.Name()))
		if err != nil {
			return nil, 0, err
		}
		for _, qDir := range qDirs {
			if !qDir.IsDir() {
				continue
			}
			repDirs, err := os.ReadDir(filepath.Join(runsDir, armDir.Name(), qDir.Name()))
			if err != nil {
				return nil, 0, err
			}
			for _, repDir := range repDirs {
				dir := filepath.Join(runsDir, armDir.Name(), qDir.Name(), repDir.Name())
				if _, err := os.Stat(filepath.Join(dir, "meta.json")); err == nil {
					dirs = append(dirs, dir)
				} else if _, err := os.Stat(filepath.Join(dir, "stream.jsonl")); err == nil {
					unfinished++
				}
			}
		}
	}
	return dirs, unfinished, nil
}
