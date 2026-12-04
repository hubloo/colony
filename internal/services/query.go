package services

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrStatementFailed is returned when the database refused the statement of colony db sql: a write
// in its read-only transaction, several statements, or an error of the statement itself.
var ErrStatementFailed = errors.New("STATEMENT_FAILED")

// Bounds of a statement of colony db sql.
const (
	// QueryRows is how many rows it prints at most.
	QueryRows = 500
	// QueryValue is how many characters of a value it prints at most.
	QueryValue = 1000
	// QueryBytes is how many bytes of a table it prints at most, the spaces lining up its columns
	// included.
	QueryBytes = 1 << 20
	// QueryTimeout is how long it runs at most.
	QueryTimeout = time.Minute
	// queryGrace is the time left beyond QueryTimeout to connect and to roll back.
	queryGrace = 10 * time.Second
)

// postgresURL is the address of a database of a postgres service, for the user of Colony.
func postgresURL(host, port, db string) string {
	return fmt.Sprintf("postgres://%s:%s@%s/%s", User, Password, net.JoinHostPort(host, port), db)
}

// Query runs one statement on the database db of a postgres service of a workspace, at the address
// the commands of its environments reach it, and gives its rows as text (ReadOnlyQuery).
func (s *workspaces) Query(ctx context.Context, workspace, service, db, statement string) (string, error) {
	if !identifier.MatchString(db) {
		return "", fmt.Errorf("database %q: not an identifier", db)
	}
	address, err := s.Address(workspace, service, defaultPorts[Postgres])
	if err != nil {
		return "", err
	}
	host, port, _ := net.SplitHostPort(address)
	return ReadOnlyQuery(ctx, postgresURL(host, port, db), statement)
}

// ReadOnlyQuery runs one statement on the database of url in a read-only transaction, rolled back
// after it whatever it did, and gives its rows as text: the names of the columns, then a line per
// row, NULL for a null, at most QueryRows rows and QueryBytes of text, each value cut at QueryValue
// characters. The extended protocol carries it: a text holding several statements is refused
// whole. What the database refuses is ErrStatementFailed, with its error.
func ReadOnlyQuery(ctx context.Context, url, statement string) (string, error) {
	config, err := pgx.ParseConfig(url)
	if err != nil {
		return "", fmt.Errorf("address of the database: %w", err)
	}
	// Text results, the extended protocol without a prepared statement.
	config.DefaultQueryExecMode = pgx.QueryExecModeExec
	config.RuntimeParams["application_name"] = "colony db sql"
	config.RuntimeParams["statement_timeout"] = strconv.FormatInt(QueryTimeout.Milliseconds(), 10)
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout+queryGrace)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return "", fmt.Errorf("connect to %s: %w", config.Database, err)
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return "", fmt.Errorf("begin a read-only transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, statement)
	if err != nil {
		return "", refused(err)
	}
	out, err := table(rows)
	if err != nil {
		return "", refused(err)
	}
	return out, nil
}

// refused names an error of the database as the refusal of the statement.
func refused(err error) error {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		return fmt.Errorf("%w: %s", ErrStatementFailed, pgErr.Error())
	}
	return fmt.Errorf("statement: %w", err)
}

// resultRows are the rows of a statement, as pgx reads them.
type resultRows interface {
	Close()
	Err() error
	CommandTag() pgconn.CommandTag
	FieldDescriptions() []pgconn.FieldDescription
	Next() bool
	RawValues() [][]byte
}

// table reads rows and writes them aligned under the names of their columns, the command tag alone
// for a statement without columns. It keeps the first rows whose text, the spaces lining up its
// columns included, holds in QueryBytes, QueryRows at most: a long value widens its column on every
// line.
func table(rows resultRows) (string, error) {
	defer rows.Close()
	var (
		names  []string
		widths []int
		lines  [][]string
		more   bool
		// surplus is how many bytes the names and the values kept take beyond one per character.
		surplus int
	)
	header := func() {
		if names != nil {
			return
		}
		fields := rows.FieldDescriptions()
		names = make([]string, len(fields))
		for i, f := range fields {
			names[i] = f.Name
		}
		widths = make([]int, len(names))
		surplus = fit(widths, names)
	}
	for rows.Next() {
		if len(lines) == QueryRows {
			more = true
			break
		}
		header()
		raw := rows.RawValues()
		line := make([]string, len(raw))
		for i, v := range raw {
			line[i] = value(v)
		}
		wider := slices.Clone(widths)
		extra := fit(wider, line)
		if printed(wider, len(lines)+1, surplus+extra) > QueryBytes {
			more = true
			break
		}
		lines, widths, surplus = append(lines, line), wider, surplus+extra
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", err //nolint:wrapcheck // refused names it
	}
	header()
	if len(names) == 0 {
		return rows.CommandTag().String() + "\n", nil
	}
	var b strings.Builder
	write := func(line []string) {
		for i, v := range line {
			if i > 0 {
				b.WriteString(" | ")
			}
			b.WriteString(v)
			if i < len(line)-1 {
				b.WriteString(strings.Repeat(" ", widths[i]-utf8.RuneCountInString(v)))
			}
		}
		b.WriteString("\n")
	}
	write(names)
	rules := make([]string, len(widths))
	for i, w := range widths {
		rules[i] = strings.Repeat("-", w)
	}
	b.WriteString(strings.Join(rules, "-+-") + "\n")
	for _, line := range lines {
		write(line)
	}
	switch {
	case more:
		_, _ = fmt.Fprintf(&b, "(the first %d rows: narrow the statement, with fewer columns, where or limit, for the others)\n", len(lines))
	case len(lines) == 1:
		b.WriteString("(1 row)\n")
	default:
		_, _ = fmt.Fprintf(&b, "(%d rows)\n", len(lines))
	}
	return b.String(), nil
}

// fit widens widths to the characters of the values of line, and gives how many bytes those values
// take beyond one per character.
func fit(widths []int, line []string) int {
	surplus := 0
	for i, v := range line {
		n := utf8.RuneCountInString(v)
		widths[i] = max(widths[i], n)
		surplus += len(v) - n
	}
	return surplus
}

// printed is how many bytes at most a table of rows lines takes at widths, with the line of its
// names and its rule, surplus the bytes of its names and values beyond one per character: each line
// is its widths, " | " between them and its line break.
func printed(widths []int, rows, surplus int) int {
	if len(widths) == 0 {
		return 0
	}
	line := 3*(len(widths)-1) + 1
	for _, w := range widths {
		line += w
	}
	return (rows+2)*line + surplus
}

// value is a value as text on one line: NULL for a null, its line breaks and tabs escaped, cut at
// QueryValue characters.
func value(raw []byte) string {
	if raw == nil {
		return "NULL"
	}
	v := strings.NewReplacer("\n", `\n`, "\r", `\r`, "\t", `\t`).Replace(string(raw))
	if utf8.RuneCountInString(v) > QueryValue {
		v = string([]rune(v)[:QueryValue]) + "…"
	}
	return v
}
