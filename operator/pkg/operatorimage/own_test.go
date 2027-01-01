/*
Copyright 2025 Konflux CI.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package operatorimage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

type failingCountingReader struct {
	client.Reader
	calls int
	err   error
}

func (r *failingCountingReader) Get(
	_ context.Context, _ client.ObjectKey, _ client.Object, _ ...client.GetOption,
) error {
	r.calls++
	return r.err
}

func overrideServiceAccountNamespacePath(t *testing.T, path string) {
	t.Helper()
	prev := serviceAccountNamespacePath
	serviceAccountNamespacePath = path
	t.Cleanup(func() { serviceAccountNamespacePath = prev })
}

func TestResolveOwn(t *testing.T) {
	g := gomega.NewWithT(t)

	scheme := runtime.NewScheme()
	g.Expect(corev1.AddToScheme(scheme)).To(gomega.Succeed())

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "op-pod", Namespace: "konflux-operator"},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: "sidecar", Image: "sidecar:v1"},
				{Name: ManagerContainerName, Image: "quay.io/konflux-ci/konflux-operator:abc"},
			},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pod).Build()

	t.Setenv(PodNameEnv, "op-pod")
	t.Setenv(PodNamespaceEnv, "konflux-operator")

	img, err := ResolveOwn(context.Background(), c)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(img).To(gomega.Equal("quay.io/konflux-ci/konflux-operator:abc"))
}

func TestResolveOwnMissingContainer(t *testing.T) {
	g := gomega.NewWithT(t)

	scheme := runtime.NewScheme()
	g.Expect(corev1.AddToScheme(scheme)).To(gomega.Succeed())

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "op-pod", Namespace: "ns"},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "other", Image: "x:1"}},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pod).Build()
	t.Setenv(PodNameEnv, "op-pod")
	t.Setenv(PodNamespaceEnv, "ns")

	_, err := ResolveOwn(context.Background(), c)
	g.Expect(err).To(gomega.HaveOccurred())
}

func TestResolveOwnWithRetrySucceeds(t *testing.T) {
	g := gomega.NewWithT(t)

	scheme := runtime.NewScheme()
	g.Expect(corev1.AddToScheme(scheme)).To(gomega.Succeed())

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "op-pod", Namespace: "ns"},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: ManagerContainerName, Image: "img:retry"},
			},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pod).Build()
	t.Setenv(PodNameEnv, "op-pod")
	t.Setenv(PodNamespaceEnv, "ns")

	img, err := ResolveOwnWithRetry(context.Background(), c, wait.Backoff{Steps: 1})
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(img).To(gomega.Equal("img:retry"))
}

func TestResolveOwnMissingEnv(t *testing.T) {
	g := gomega.NewWithT(t)
	t.Setenv(PodNameEnv, "")
	t.Setenv(PodNamespaceEnv, "")
	scheme := runtime.NewScheme()
	g.Expect(corev1.AddToScheme(scheme)).To(gomega.Succeed())
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	_, err := ResolveOwn(context.Background(), c)
	g.Expect(err).To(gomega.HaveOccurred())
}

func TestResolveOwnUsesHostnameFallback(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := runtime.NewScheme()
	g.Expect(corev1.AddToScheme(scheme)).To(gomega.Succeed())

	host, err := os.Hostname()
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(host).NotTo(gomega.BeEmpty())

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: host, Namespace: "ns"},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: ManagerContainerName, Image: "img:host"}},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pod).Build()
	t.Setenv(PodNameEnv, "")
	t.Setenv(PodNamespaceEnv, "ns")

	img, err := ResolveOwn(context.Background(), c)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(img).To(gomega.Equal("img:host"))
}

func TestResolveOwnWithRetryExhausted(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := runtime.NewScheme()
	g.Expect(corev1.AddToScheme(scheme)).To(gomega.Succeed())
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	t.Setenv(PodNameEnv, "missing")
	t.Setenv(PodNamespaceEnv, "ns")

	_, err := ResolveOwnWithRetry(context.Background(), c, wait.Backoff{Steps: 1, Duration: time.Millisecond})
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("resolve operator image after retries")))
}

func TestResolveOwnWithRetryNoExtraCallOnExhaustion(t *testing.T) {
	g := gomega.NewWithT(t)
	simulatedErr := errors.New("simulated API error")
	reader := &failingCountingReader{err: simulatedErr}
	t.Setenv(PodNameEnv, "op-pod")
	t.Setenv(PodNamespaceEnv, "ns")

	_, err := ResolveOwnWithRetry(context.Background(), reader, wait.Backoff{Steps: 2, Duration: time.Millisecond})
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("resolve operator image after retries")))
	g.Expect(errors.Is(err, simulatedErr)).To(gomega.BeTrue())
	g.Expect(reader.calls).To(gomega.Equal(2))
}

func TestResolveOwnWithRetryCanceledContext(t *testing.T) {
	g := gomega.NewWithT(t)
	reader := &failingCountingReader{err: errors.New("simulated API error")}
	t.Setenv(PodNameEnv, "op-pod")
	t.Setenv(PodNamespaceEnv, "ns")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := ResolveOwnWithRetry(ctx, reader, wait.Backoff{Steps: 2, Duration: time.Millisecond})
	g.Expect(errors.Is(err, context.Canceled)).To(gomega.BeTrue())
	g.Expect(reader.calls).To(gomega.Equal(0))
}

func TestResolveOwnPodGetFailure(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := runtime.NewScheme()
	g.Expect(corev1.AddToScheme(scheme)).To(gomega.Succeed())
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	t.Setenv(PodNameEnv, "no-such-pod")
	t.Setenv(PodNamespaceEnv, "ns")
	_, err := ResolveOwn(context.Background(), c)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("get operator pod")))
}

func TestPodNamespaceFromServiceAccountFileMissing(t *testing.T) {
	g := gomega.NewWithT(t)
	overrideServiceAccountNamespacePath(t, filepath.Join(t.TempDir(), "missing-namespace"))
	t.Setenv(PodNameEnv, "op")
	t.Setenv(PodNamespaceEnv, "")
	scheme := runtime.NewScheme()
	g.Expect(corev1.AddToScheme(scheme)).To(gomega.Succeed())
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	_, err := ResolveOwn(context.Background(), c)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("serviceaccount namespace")))
}

func TestPodNamespaceFromServiceAccountFile(t *testing.T) {
	g := gomega.NewWithT(t)
	saFile := filepath.Join(t.TempDir(), "namespace")
	g.Expect(os.WriteFile(saFile, []byte("from-sa\n"), 0o600)).To(gomega.Succeed())
	overrideServiceAccountNamespacePath(t, saFile)

	scheme := runtime.NewScheme()
	g.Expect(corev1.AddToScheme(scheme)).To(gomega.Succeed())
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "op", Namespace: "from-sa"},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: ManagerContainerName, Image: "img:sa"}},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pod).Build()
	t.Setenv(PodNameEnv, "op")
	t.Setenv(PodNamespaceEnv, "")

	img, err := ResolveOwn(context.Background(), c)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(img).To(gomega.Equal("img:sa"))
}

func TestPodNamespaceFromEmptyServiceAccountFile(t *testing.T) {
	g := gomega.NewWithT(t)
	saFile := filepath.Join(t.TempDir(), "namespace")
	g.Expect(os.WriteFile(saFile, []byte("  \n"), 0o600)).To(gomega.Succeed())
	overrideServiceAccountNamespacePath(t, saFile)
	t.Setenv(PodNameEnv, "op")
	t.Setenv(PodNamespaceEnv, "")
	scheme := runtime.NewScheme()
	g.Expect(corev1.AddToScheme(scheme)).To(gomega.Succeed())
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	_, err := ResolveOwn(context.Background(), c)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("serviceaccount namespace empty")))
}

func TestResolveOwnEmptyContainerImage(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := runtime.NewScheme()
	g.Expect(corev1.AddToScheme(scheme)).To(gomega.Succeed())
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "op", Namespace: "ns"},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: ManagerContainerName, Image: ""}},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pod).Build()
	t.Setenv(PodNameEnv, "op")
	t.Setenv(PodNamespaceEnv, "ns")
	_, err := ResolveOwn(context.Background(), c)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("has no container")))
}
