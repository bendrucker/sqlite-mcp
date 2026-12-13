package querylog

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func lines(t *testing.T, path string) []Entry {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []Entry
	s := bufio.NewScanner(f)
	for s.Scan() {
		var e Entry
		if err := json.Unmarshal(s.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

func TestRotate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.jsonl")
	l, err := Open(path, 300)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		l.Log(Entry{Tool: "query", Database: "app", SQL: "SELECT 1", Rows: i})
	}
	l.Close()
	cur, old := lines(t, path), lines(t, path+".1")
	if len(cur) == 0 || len(old) == 0 || len(cur)+len(old) > 5 {
		t.Errorf("current %d, rotated %d", len(cur), len(old))
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode())
	}
	var nilLogger *Logger
	nilLogger.Log(Entry{})
}
