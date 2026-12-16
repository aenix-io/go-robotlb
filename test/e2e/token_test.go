//go:build e2e

package e2e_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestTokenSecretFromAnEarlierRunIsReplaced(t *testing.T) {
	_, err := kube.CoreV1().Namespaces().Create(t.Context(),
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: releaseNamespace}}, metav1.CreateOptions{})
	if !apierrors.IsAlreadyExists(err) {
		require.NoError(t, err)
	}

	secrets := kube.CoreV1().Secrets(releaseNamespace)
	err = secrets.Delete(t.Context(), tokenSecret, metav1.DeleteOptions{})
	if !apierrors.IsNotFound(err) {
		require.NoError(t, err)
	}
	_, err = secrets.Create(t.Context(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: tokenSecret},
		StringData: map[string]string{"ROBOTLB_HCLOUD_TOKEN": "old"},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	tokenInSecret(t)

	stored, err := secrets.Get(t.Context(), tokenSecret, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, strings.Repeat("0123456789abcdef", 4), string(stored.Data["ROBOTLB_HCLOUD_TOKEN"]))
}
