package docs_test

import (
	"bufio"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/internal/annotations"
)

func TestAnnotationReferenceListsEveryAnnotationTheControllerReads(t *testing.T) {
	t.Parallel()

	assert.ElementsMatch(t, annotationKeys(t, "../internal/annotations/annotations.go"), annotationRows(t, "annotations.md"))
}

// annotationKeys reads the constants of path declared as Prefix + "name".
func annotationKeys(t *testing.T, path string) []string {
	t.Helper()

	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	require.NoError(t, err)

	var keys []string

	ast.Inspect(file, func(node ast.Node) bool {
		sum, ok := node.(*ast.BinaryExpr)
		if !ok || sum.Op != token.ADD {
			return true
		}

		prefix, isIdent := sum.X.(*ast.Ident)
		name, isString := sum.Y.(*ast.BasicLit)

		if isIdent && prefix.Name == "Prefix" && isString && name.Kind == token.STRING {
			unquoted, err := strconv.Unquote(name.Value)
			require.NoError(t, err)

			keys = append(keys, annotations.Prefix+unquoted)
		}

		return true
	})

	require.NotEmpty(t, keys)

	return keys
}

// annotationRows reads the first cell of the table rows of the reference
// that name an annotation: | `robotlb/name` | value | without it |.
func annotationRows(t *testing.T, path string) []string {
	t.Helper()

	file, err := os.Open(path)
	require.NoError(t, err)

	defer func() { require.NoError(t, file.Close()) }()

	var keys []string

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "| `"+annotations.Prefix) {
			continue
		}

		cells := strings.Split(strings.Trim(line, "| "), " | ")
		require.Len(t, cells, 3, "a row has an annotation, a value and what applies without it: %s", line)

		keys = append(keys, strings.Trim(cells[0], "`"))
	}

	require.NoError(t, scanner.Err())

	return keys
}
