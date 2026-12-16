package sandbox

import (
	"strings"

	"github.com/mattn/go-sqlite3"
)

// SQLITE_RECURSIVE and SQLITE_SAVEPOINT, which go-sqlite3 does not export.
const (
	sqliteSavepoint = 32
	sqliteRecursive = 33
)

// Authorize is the sqlite3_set_authorizer callback. It denies everything it
// does not recognize as a read.
func Authorize(action int, arg1, arg2, _ string) int {
	switch action {
	case sqlite3.SQLITE_SELECT, sqlite3.SQLITE_READ, sqliteRecursive:
		return sqlite3.SQLITE_OK
	case sqlite3.SQLITE_FUNCTION:
		// arg1 is unused for functions; arg2 is the function name.
		if allowedFunctions[strings.ToLower(arg2)] {
			return sqlite3.SQLITE_OK
		}
	case sqlite3.SQLITE_PRAGMA:
		// arg1 is the pragma name, arg2 its argument. Every allowed pragma
		// takes a table or index name and only reports on it.
		if allowedPragmas[strings.ToLower(arg1)] && arg2 != "" {
			return sqlite3.SQLITE_OK
		}
	}
	return sqlite3.SQLITE_DENY
}

var allowedPragmas = set(
	"table_info", "table_xinfo", "table_list",
	"index_list", "index_info", "index_xinfo",
	"foreign_key_list",
)

// allowedFunctions are SQLite's core scalar, aggregate, window, date, math and
// JSON functions. Left out on purpose: load_extension, fts3_tokenizer,
// sqlite_compileoption_*, sqlite_offset, and anything an app or extension
// might register.
var allowedFunctions = set(
	// Core scalar.
	"abs", "char", "coalesce", "concat", "concat_ws", "format", "glob", "hex",
	"ifnull", "iif", "if", "instr", "length", "like", "likelihood", "likely", "lower",
	"ltrim", "max", "min", "nullif", "octet_length", "printf", "quote",
	"random", "randomblob", "replace", "round", "rtrim", "sign", "soundex",
	"substr", "substring", "trim", "typeof", "unhex", "unicode", "unlikely",
	"upper", "zeroblob", "sqlite_version",
	// Aggregate.
	"avg", "count", "group_concat", "string_agg", "sum", "total", "median",
	"percentile", "percentile_cont", "percentile_disc",
	// Window.
	"row_number", "rank", "dense_rank", "percent_rank", "cume_dist", "ntile",
	"lag", "lead", "first_value", "last_value", "nth_value",
	// Date and time.
	"date", "time", "datetime", "julianday", "unixepoch", "strftime", "timediff",
	// Math.
	"acos", "acosh", "asin", "asinh", "atan", "atan2", "atanh", "ceil",
	"ceiling", "cos", "cosh", "degrees", "exp", "floor", "ln", "log", "log10",
	"log2", "mod", "pi", "pow", "power", "radians", "sin", "sinh", "sqrt",
	"tan", "tanh", "trunc",
	// JSON.
	"json", "jsonb", "json_array", "jsonb_array", "json_array_length",
	"json_error_position", "json_extract", "jsonb_extract", "json_insert",
	"jsonb_insert", "json_object", "jsonb_object", "json_patch", "jsonb_patch",
	"json_pretty", "json_quote", "json_remove", "jsonb_remove", "json_replace",
	"jsonb_replace", "json_set", "jsonb_set", "json_type", "json_valid",
	"json_group_array", "jsonb_group_array", "json_group_object",
	"jsonb_group_object", "json_each", "json_tree", "->", "->>",
)

func set(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

// setupAuthorizer is the authorizer while Apply creates views. It allows what
// Authorize allows, plus what creating, materializing and rolling back temp
// objects takes: savepoints, creating or dropping the one temp view or table
// being set up, and writes to the temp schema's own tables. Its only pragma
// beyond Authorize's is query_only=ON, so Apply can lock the connection
// before swapping in Authorize. Nothing in main can be written.
type setupAuthorizer struct {
	// object is the temp view or table Apply is creating, if any.
	object string
}

func (a *setupAuthorizer) allow(name string) { a.object = name }

func (a *setupAuthorizer) authorize(action int, arg1, arg2, db string) int {
	if Authorize(action, arg1, arg2, db) == sqlite3.SQLITE_OK {
		return sqlite3.SQLITE_OK
	}
	switch action {
	case sqliteSavepoint:
		return sqlite3.SQLITE_OK
	case sqlite3.SQLITE_CREATE_TEMP_VIEW, sqlite3.SQLITE_CREATE_TEMP_TABLE,
		sqlite3.SQLITE_DROP_TEMP_VIEW, sqlite3.SQLITE_DROP_TEMP_TABLE:
		// arg1 is the object's name.
		if a.object != "" && strings.EqualFold(arg1, a.object) {
			return sqlite3.SQLITE_OK
		}
	case sqlite3.SQLITE_INSERT, sqlite3.SQLITE_UPDATE, sqlite3.SQLITE_DELETE:
		// arg1 is the table, db its schema.
		if db == "temp" {
			return sqlite3.SQLITE_OK
		}
	case sqlite3.SQLITE_PRAGMA:
		if strings.EqualFold(arg1, "query_only") && strings.EqualFold(arg2, "ON") {
			return sqlite3.SQLITE_OK
		}
	}
	return sqlite3.SQLITE_DENY
}
