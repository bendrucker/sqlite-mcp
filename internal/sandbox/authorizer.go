package sandbox

import (
	"strings"

	"github.com/mattn/go-sqlite3"
)

// sqliteRecursive is SQLITE_RECURSIVE, which go-sqlite3 does not export.
const sqliteRecursive = 33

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
