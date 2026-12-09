package naming_test

import (
	"fmt"
	"hash/fnv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/internal/naming"
)

func TestDefaultNameIsServiceDotNamespaceAndTheLegacyNameIsTheService(t *testing.T) {
	t.Parallel()

	name, legacy := naming.For("", "", "web", "shop")

	assert.Equal(t, "web.shop", name)
	assert.Equal(t, "web", legacy)
}

func TestDefaultNameStartsWithTheClusterNameWhenOneIsSet(t *testing.T) {
	t.Parallel()

	name, legacy := naming.For("", "prod", "web", "shop")

	assert.Equal(t, "prod.web.shop", name)
	assert.Equal(t, "web", legacy, "the legacy name never carries the cluster name")
}

func TestExplicitNameIsUsedAsIsWithoutClusterNameOrLegacyName(t *testing.T) {
	t.Parallel()

	name, legacy := naming.For("edge", "prod", "web", "shop")

	assert.Equal(t, "edge", name)
	assert.Empty(t, legacy)
}

func TestDefaultNameOfExactly128CharactersIsKept(t *testing.T) {
	t.Parallel()

	service := strings.Repeat("s", 60)
	namespace := strings.Repeat("n", naming.MaxLength-len("c.")-len(service)-1)

	name, _ := naming.For("", "c", service, namespace)

	assert.Len(t, name, naming.MaxLength)
	assert.Equal(t, "c."+service+"."+namespace, name)
}

func TestDefaultNameLongerThan128CharactersEndsInTheHashOfTheWholeName(t *testing.T) {
	t.Parallel()

	service := strings.Repeat("s", 63)

	for _, namespace := range []string{strings.Repeat("n", 63), strings.Repeat("n", 62) + "m"} {
		full := "a-cluster-name." + service + "." + namespace
		hash := fnv.New64a()
		_, _ = hash.Write([]byte(full))

		name, _ := naming.For("", "a-cluster-name", service, namespace)

		assert.Len(t, name, naming.MaxLength)
		assert.Equal(t, full[:111]+"-"+fmt.Sprintf("%016x", hash.Sum64()), name)
	}
}

func TestDefaultNamesThatShareTheFirst111CharactersStayDistinct(t *testing.T) {
	t.Parallel()

	service := strings.Repeat("s", 63)
	first, _ := naming.For("", "c", service, strings.Repeat("n", 62)+"a")
	second, _ := naming.For("", "c", service, strings.Repeat("n", 62)+"b")

	require.Len(t, first, naming.MaxLength, "the names are cut")
	assert.NotEqual(t, first, second)
}
