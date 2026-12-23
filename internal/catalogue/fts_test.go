package catalogue

import (
	"database/sql"
	"testing"

	_ "modernc.org/sqlite"
)

// The catalogue's search needs a driver that supports FTS5 with prefix indexes.
func TestDriverHasFTS5(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if _, err := db.Exec(`CREATE VIRTUAL TABLE f USING fts5(a, prefix='2 3'); INSERT INTO f VALUES('half-life dragon')`); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM f WHERE f MATCH '"dra"*'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}
