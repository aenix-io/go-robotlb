package docs_test

import (
	"bufio"
	"os"
	"strings"
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/cmd/robotlb/cmd"
)

// setting is a row of the reference: the environment variable and the
// default of a flag.
type setting struct {
	Variable string
	Default  string
}

func TestConfigurationReferenceListsEveryFlagWithItsVariableAndDefault(t *testing.T) {
	t.Parallel()

	want := map[string]setting{}

	cmd.NewRootCommand("", "", nil).Flags().VisitAll(func(flag *pflag.Flag) {
		def := "empty"
		if flag.DefValue != "" {
			def = "`" + flag.DefValue + "`"
		}

		want["`--"+flag.Name+"`"] = setting{
			Variable: "`ROBOTLB_" + strings.ToUpper(strings.ReplaceAll(flag.Name, "-", "_")) + "`",
			Default:  def,
		}
	})

	assert.Equal(t, want, referenceRows(t, "configuration.md"))
}

// referenceRows reads the table rows of the reference whose first cell is
// a flag: | `--flag` | `ROBOTLB_FLAG` | default | description |.
func referenceRows(t *testing.T, path string) map[string]setting {
	t.Helper()

	file, err := os.Open(path)
	require.NoError(t, err)

	defer func() { require.NoError(t, file.Close()) }()

	rows := map[string]setting{}

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "| `--") {
			continue
		}

		cells := strings.Split(strings.Trim(line, "| "), " | ")
		require.Len(t, cells, 4, "a row has a flag, a variable, a default and a description: %s", line)
		require.NotContains(t, rows, cells[0], "a flag is listed once")

		rows[cells[0]] = setting{Variable: cells[1], Default: cells[2]}
	}

	require.NoError(t, scanner.Err())

	return rows
}
