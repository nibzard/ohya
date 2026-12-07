package mcpserver

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/memory"
)

const databaseDocSQLBlockCount = 31

func databaseDoc(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "DB.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestDatabaseDocRecipesRunVerbatim(t *testing.T) {
	blocks := publishedSQLBlocks(t, "DB.md", databaseDoc(t), databaseDocSQLBlockCount)
	e := openPublishedRecipesHub(t)
	ran := make([]memory.Result, len(blocks))
	for i, block := range blocks {
		if strings.Contains(block, ":after_id") {
			block = strings.NewReplacer(":after_id", "0", ":writer_id", "'dev1'").Replace(block)
		}
		res := runPublishedRecipe(t, e, block)
		if res.Truncated {
			t.Fatalf("DB.md recipe %d truncated (%s):\n%s", i+1, res.TruncationReason, block)
		}
		if res.RowCount == 0 {
			t.Fatalf("DB.md recipe %d returned no rows over the seeded hub:\n%s", i+1, block)
		}
		if !ftsRecipeBoundedOrRanked(block) {
			t.Fatalf("DB.md recipe %d has an unbounded FTS recipe without rank sort:\n%s", i+1, block)
		}
		ran[i] = res
	}
	find := func(marker string) memory.Result {
		t.Helper()
		var found []memory.Result
		for i, block := range blocks {
			if strings.Contains(block, marker) {
				found = append(found, ran[i])
			}
		}
		if len(found) != 1 {
			t.Fatalf("marker %q matched %d DB.md recipes, want exactly 1", marker, len(found))
		}
		return found[0]
	}

	replays := find("count(*) AS replay_copies")
	if len(replays.Rows) != 1 || replays.Rows[0][0] != int64(1) {
		t.Fatalf("replay-copies recipe of DB.md = %v, want exactly the one seeded replay copy of claude-code:dev1:s2", replays.Rows)
	}
	var resume []int64
	for _, row := range find("ORDER BY ev.time_ms DESC, ev.id DESC LIMIT 50").Rows {
		id, ok := row[0].(int64)
		if !ok {
			t.Fatalf("first result column = %T (%v), want an event id", row[0], row[0])
		}
		resume = append(resume, id)
	}
	if !slices.Equal(resume, []int64{1, 2, 3}) {
		t.Fatalf("resume step 2 of DB.md = %v, want the three records of claude-code:dev1:s1 oldest-first", resume)
	}

	recordRead := find("substr(text, 1, 40000) AS text FROM events WHERE id = 42")
	if len(recordRead.Rows) != 1 || recordRead.Rows[0][0] != int64(42) || recordRead.Rows[0][4] != "inspect me by id" {
		t.Fatalf("record read of DB.md = %v, want event 42 with its text", recordRead.Rows)
	}
}
