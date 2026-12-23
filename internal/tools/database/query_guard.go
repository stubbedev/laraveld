package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/ajitpratap0/GoSQLX/pkg/gosqlx"
	sqlmodels "github.com/ajitpratap0/GoSQLX/pkg/models"
	"github.com/ajitpratap0/GoSQLX/pkg/sql/ast"
	"github.com/ajitpratap0/GoSQLX/pkg/sql/keywords"
	"github.com/ajitpratap0/GoSQLX/pkg/sql/tokenizer"
)

// modeNoBackslashEscapes is the MySQL sql_mode that makes backslashes ordinary
// characters in strings.
const modeNoBackslashEscapes = "NO_BACKSLASH_ESCAPES"

// Why checkReadOnlyQuery refuses a query.
var (
	errQueryEmpty             = errors.New("empty query")
	errQueryMultiple          = errors.New("multiple statements are not allowed")
	errQueryNotRead           = errors.New("only read-only statements are allowed")
	errQueryInto              = errors.New("SELECT ... INTO is not allowed")
	errQueryLocks             = errors.New("locking reads are not allowed")
	errQueryExplainOption     = errors.New("unsupported EXPLAIN option")
	errQueryExecutableComment = errors.New("executable comments are not allowed")
	errQueryBackslash         = errors.New("backslashes are not allowed under sql_mode " + modeNoBackslashEscapes)
	errQueryEscapedQuote      = errors.New(`\" is not allowed; use single quotes, or double the quote`)
	errPragmaAssignment       = errors.New("PRAGMA assignments are not allowed")
	errPragmaValue            = errors.New("PRAGMA with a value changes the setting")
	errPragmaNotAllowed       = errors.New("not an allowed read-only pragma")
)

// checkReadOnlyQuery is the security boundary of db_query: it returns nil only
// for a single statement that reads, judged on its syntax tree in dialect.
func checkReadOnlyQuery(ctx context.Context, query string, dialect keywords.SQLDialect) error {
	// MySQL reads \" in a double-quoted string as an escaped quote, while the
	// parser ends the string there.
	if dialect == keywords.DialectMySQL && strings.Contains(query, `\"`) {
		return errQueryEscapedQuote
	}

	query = strings.Map(serverRune, query)

	tokens, err := queryTokens(query, dialect)
	if err != nil {
		return err
	}

	tree, err := gosqlx.ParseTree(ctx, query, gosqlx.WithDialect(string(dialect)))
	if err != nil {
		return fmt.Errorf("parse query: %w", err)
	}
	defer tree.Release()

	statements := tree.Statements()

	switch len(statements) {
	case 0:
		return errQueryEmpty
	case 1:
	default:
		return errQueryMultiple
	}

	if pragma, ok := statements[0].(*ast.PragmaStatement); ok {
		return checkPragma(pragma, tokens)
	}

	var refusal error

	tree.Walk(func(node ast.Node) bool {
		if refusal == nil {
			refusal = checkReadOnlyNode(node)
		}

		return refusal == nil
	})

	return refusal
}

// serverRune replaces a non-ASCII symbol or space with a character that may
// appear in a name, which is how the servers read it. The parser instead takes
// typographic quotes for string delimiters.
func serverRune(char rune) rune {
	if char > unicode.MaxASCII && !unicode.IsLetter(char) {
		return '_'
	}

	return char
}

// queryTokens tokenizes query, refusing MySQL and MariaDB executable comments:
// whether the server runs their content depends on its flavour and version, so
// no single syntax tree stands for the query.
func queryTokens(query string, dialect keywords.SQLDialect) ([]sqlmodels.TokenWithSpan, error) {
	lexer, err := tokenizer.NewWithDialect(dialect)
	if err != nil {
		return nil, fmt.Errorf("create %s tokenizer: %w", dialect, err)
	}

	lexer.KeepExecutableComments(true)

	tokens, err := lexer.TokenizeString(query)
	if err != nil {
		return nil, fmt.Errorf("tokenize query: %w", err)
	}

	for _, comment := range lexer.Comments {
		if strings.HasPrefix(comment.Text, "/*!") || strings.HasPrefix(comment.Text, "/*M!") {
			return nil, fmt.Errorf("%w: %s", errQueryExecutableComment, comment.Text)
		}
	}

	return tokens, nil
}

// checkStringEscapes refuses a query containing a backslash when the MySQL
// server's sql_mode makes it an ordinary character: the parser reads it as an
// escape, so the two would disagree on where a string ends.
func checkStringEscapes(query, sqlMode string) error {
	if strings.Contains(query, `\`) && slices.Contains(strings.Split(sqlMode, ","), modeNoBackslashEscapes) {
		return errQueryBackslash
	}

	return nil
}

// checkReadOnlyNode refuses a syntax tree node that is, or could be, anything
// but a read. Statement kinds it does not know are refused.
func checkReadOnlyNode(node ast.Node) error {
	switch stmt := node.(type) {
	case *ast.SelectStatement:
		return checkSelect(stmt)
	case *ast.ExplainStatement:
		return checkExplainOptions(stmt.Options)
	case *ast.UtilityStatement:
		if stmt.Kind == "SHOW" || stmt.Kind == "EXPLAIN" {
			return nil
		}

		return fmt.Errorf("%w (got %s)", errQueryNotRead, stmt.Kind)
	case *ast.SetOperation, *ast.Values, *ast.ShowStatement, *ast.DescribeStatement,
		*ast.WithClause, *ast.CommonTableExpr, *ast.TableReference, *ast.JoinGroup,
		*ast.WindowSpec, *ast.WindowFrame:
		return nil
	case ast.Statement:
		return fmt.Errorf("%w (got %s)", errQueryNotRead, stmt.TokenLiteral())
	default:
		return nil
	}
}

func checkSelect(stmt *ast.SelectStatement) error {
	if stmt.Extras != nil && stmt.Extras.Into != nil {
		return errQueryInto
	}

	if stmt.For != nil {
		return errQueryLocks
	}

	return nil
}

// checkExplainOptions refuses words that are not EXPLAIN options. The parser
// takes everything between EXPLAIN and the SELECT as options, which hides the
// write in EXPLAIN ANALYZE CREATE TABLE t AS SELECT.
func checkExplainOptions(options string) error {
	words := strings.FieldsFunc(options, func(char rune) bool {
		return char != '_' && !unicode.IsLetter(char) && !unicode.IsDigit(char)
	})

	unknown := slices.IndexFunc(words, func(word string) bool {
		return !isExplainOptionWord(strings.ToUpper(word))
	})
	if unknown >= 0 {
		return fmt.Errorf("%w %s", errQueryExplainOption, words[unknown])
	}

	return nil
}

func isExplainOptionWord(word string) bool {
	switch word {
	case "ANALYZE", "ANALYSE", "VERBOSE", "COSTS", "SETTINGS", "GENERIC_PLAN", "BUFFERS",
		"SERIALIZE", "WAL", "TIMING", "SUMMARY", "MEMORY", "FORMAT",
		"EXTENDED", "PARTITIONS", "QUERY", "PLAN",
		"TEXT", "XML", "JSON", "YAML", "TREE", "TRADITIONAL", "BINARY", "NONE",
		"ON", "OFF", "TRUE", "FALSE", "0", "1":
		return true
	default:
		return false
	}
}

// isIntrospectionPragma reports pragmas that only read, whatever their
// argument (a table or index name).
func isIntrospectionPragma(name string) bool {
	switch name {
	case "table_info", "table_xinfo", "table_list",
		"index_list", "index_info", "index_xinfo",
		"foreign_key_list", "foreign_key_check", "database_list",
		"collation_list", "function_list", "module_list", "pragma_list",
		"compile_options", "integrity_check", "quick_check":
		return true
	default:
		return false
	}
}

// isSettingPragma reports pragmas that read a setting when bare but write it
// when given a value, as `= v` or `(v)`, so they are allowed only without one.
func isSettingPragma(name string) bool {
	switch name {
	case "page_count", "page_size", "freelist_count", "encoding",
		"user_version", "schema_version", "application_id",
		"journal_mode", "foreign_keys":
		return true
	default:
		return false
	}
}

// checkPragma allows a PRAGMA only when it reads: an introspection pragma, or a
// setting pragma with no value. Most others change connection or database
// settings, by assignment or (optimize, wal_checkpoint, …) just by running.
// Values are looked for in tokens because the syntax tree of `user_version("")`
// is that of a bare `user_version`.
func checkPragma(pragma *ast.PragmaStatement, tokens []sqlmodels.TokenWithSpan) error {
	name := strings.ToLower(pragma.Name)

	switch {
	case hasToken(tokens, sqlmodels.TokenTypeEq):
		return errPragmaAssignment
	case isIntrospectionPragma(name):
		return nil
	case !isSettingPragma(name):
		return fmt.Errorf("PRAGMA %s is %w", name, errPragmaNotAllowed)
	case hasToken(tokens, sqlmodels.TokenTypeLParen):
		return fmt.Errorf("%w: %s", errPragmaValue, name)
	default:
		return nil
	}
}

func hasToken(tokens []sqlmodels.TokenWithSpan, kind sqlmodels.TokenType) bool {
	return slices.ContainsFunc(tokens, func(token sqlmodels.TokenWithSpan) bool {
		return token.Token.Type == kind
	})
}
