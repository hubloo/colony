package services

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeRows are the rows of a statement as pgx reads them, in text.
type fakeRows struct {
	names []string
	rows  [][][]byte
	at    int
	err   error
	tag   string
}

func (r *fakeRows) Close()                        {}
func (r *fakeRows) Err() error                    { return r.err }
func (r *fakeRows) CommandTag() pgconn.CommandTag { return pgconn.NewCommandTag(r.tag) }
func (r *fakeRows) RawValues() [][]byte           { return r.rows[r.at-1] }
func (r *fakeRows) Next() bool                    { r.at++; return r.at <= len(r.rows) }
func (r *fakeRows) FieldDescriptions() []pgconn.FieldDescription {
	fields := make([]pgconn.FieldDescription, len(r.names))
	for i, n := range r.names {
		fields[i] = pgconn.FieldDescription{Name: n}
	}
	return fields
}

// generated are rows of the columns names, each value given by its row and column.
func generated(names []string, n int, valueOf func(row, column int) string) *fakeRows {
	r := &fakeRows{names: names}
	for i := range n {
		line := make([][]byte, len(names))
		for j := range names {
			line[j] = []byte(valueOf(i, j))
		}
		r.rows = append(r.rows, line)
	}
	return r
}

func TestTheTableOfAStatement(t *testing.T) {
	t.Parallel()
	out, err := table(&fakeRows{
		names: []string{"id", "city", "note"},
		rows:  [][][]byte{{[]byte("1"), []byte("Quillon"), nil}, {[]byte("12"), []byte("Vernac"), []byte("two\nlines\tand\r")}},
	})
	require.NoError(t, err)
	assert.Equal(t, "id | city    | note\n"+
		"---+---------+------------------\n"+
		"1  | Quillon | NULL\n"+
		`12 | Vernac  | two\nlines\tand\r`+"\n"+
		"(2 rows)\n", out)

	out, err = table(&fakeRows{names: []string{"city"}})
	require.NoError(t, err)
	assert.Equal(t, "city\n----\n(0 rows)\n", out)

	out, err = table(&fakeRows{tag: "SET"})
	require.NoError(t, err)
	assert.Equal(t, "SET\n", out, "a statement without columns: its tag")

	_, err = table(&fakeRows{names: []string{"x"}, err: errors.New("gone")})
	require.ErrorContains(t, err, "gone")
}

func TestTheTableOfAStatementIsBounded(t *testing.T) {
	t.Parallel()
	out, err := table(generated([]string{"n"}, 2000, func(row, _ int) string { return strconv.Itoa(row + 1) }))
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	assert.Len(t, lines, 2+QueryRows+1)
	assert.Equal(t, "500", lines[len(lines)-2])
	assert.Equal(t, "(the first 500 rows: narrow the statement, with fewer columns, where or limit, for the others)", lines[len(lines)-1])

	out, err = table(generated([]string{"long"}, 1, func(int, int) string { return strings.Repeat("é", 1200) }))
	require.NoError(t, err)
	assert.Contains(t, out, "\n"+strings.Repeat("é", QueryValue)+"…\n(1 row)\n")

	// A row wider than 1 MiB alone: the names of its columns, none of its values.
	names := make([]string, 1100)
	for i := range names {
		names[i] = fmt.Sprintf("c%d", i+1)
	}
	out, err = table(generated(names, 1, func(int, int) string { return strings.Repeat("x", 1000) }))
	require.NoError(t, err)
	assert.Less(t, len(out), 20000, "no line of values")
	assert.NotContains(t, out, "xxx")
	assert.True(t, strings.HasPrefix(out, "c1 | c2 | c3 |"), out[:min(len(out), 40)])
	assert.True(t, strings.HasSuffix(out, "\n(the first 0 rows: narrow the statement, with fewer columns, where or limit, for the others)\n"))

	// The width of a value counts its characters, its bytes count in the bound.
	out, err = table(generated([]string{"a", "b"}, 3, func(_, column int) string { return strings.Repeat("é", column+1) }))
	require.NoError(t, err)
	assert.Equal(t, "a | b\n--+---\né | éé\né | éé\né | éé\n(3 rows)\n", out)
	assert.Zero(t, printed(nil, 3, 0))
}

func TestARefusalOfTheDatabase(t *testing.T) {
	t.Parallel()
	err := refused(&pgconn.PgError{Severity: "ERROR", Code: "25006", Message: "cannot execute DELETE in a read-only transaction"})
	require.ErrorIs(t, err, ErrStatementFailed)
	require.ErrorContains(t, err, "read-only transaction")
	err = refused(errors.New("conn closed"))
	require.NotErrorIs(t, err, ErrStatementFailed)
	assert.ErrorContains(t, err, "statement: conn closed")
}
