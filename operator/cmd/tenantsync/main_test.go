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

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/konflux-ci/konflux-ci/operator/pkg/tenantsync"
)

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	gomega.NewWithT(t).Expect(corev1.AddToScheme(scheme)).To(gomega.Succeed())
	gomega.NewWithT(t).Expect(rbacv1.AddToScheme(scheme)).To(gomega.Succeed())
	gomega.NewWithT(t).Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())
	return scheme
}

func writeKubeconfig(t *testing.T, dir, name string) string {
	t.Helper()
	g := gomega.NewWithT(t)
	path := filepath.Join(dir, name)
	g.Expect(os.WriteFile(path, []byte(`apiVersion: v1
kind: Config
clusters:
- cluster:
    server: https://127.0.0.1:1
  name: test
contexts:
- context:
    cluster: test
    user: test
  name: test
current-context: test
users:
- name: test
`), 0o600)).To(gomega.Succeed())
	return path
}

func TestStringList(t *testing.T) {
	g := gomega.NewWithT(t)
	var list stringList
	g.Expect(list.Set("a")).To(gomega.Succeed())
	g.Expect(list.Set("b")).To(gomega.Succeed())
	g.Expect(list.String()).To(gomega.Equal("a,b"))
	g.Expect(list.Set("")).To(gomega.MatchError(gomega.ContainSubstring("must not be empty")))
	g.Expect(list.Set("  ")).To(gomega.MatchError(gomega.ContainSubstring("must not be empty")))
}

func TestBuildSpokesRequiresExclusiveSources(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := testScheme(t)
	_, err := buildSpokes(scheme, "/tmp", stringList{"a"}, nil)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("not both")))

	_, err = buildSpokes(scheme, "", nil, nil)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("at least one")))

	_, err = buildSpokes(scheme, "", stringList{""}, nil)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("must not be empty")))
}

func TestBuildSpokesFromFilesAndDir(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := testScheme(t)
	dir := t.TempDir()
	path := writeKubeconfig(t, dir, "spoke.kubeconfig")

	spokes, err := buildSpokes(scheme, "", stringList{path}, stringList{"spoke-a"})
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(spokes).To(gomega.HaveLen(1))
	g.Expect(spokes[0].Name).To(gomega.Equal("spoke-a"))

	mount := filepath.Join(dir, "mount", "spoke-b")
	g.Expect(os.MkdirAll(mount, 0o755)).To(gomega.Succeed())
	g.Expect(os.WriteFile(
		filepath.Join(mount, tenantsync.SpokeKubeconfigFileName),
		[]byte(`apiVersion: v1
kind: Config
clusters:
- cluster:
    server: https://127.0.0.1:1
  name: test
contexts:
- context:
    cluster: test
    user: test
  name: test
current-context: test
users:
- name: test
`), 0o600)).To(gomega.Succeed())

	spokes, err = buildSpokes(scheme, filepath.Join(dir, "mount"), nil, nil)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(spokes).To(gomega.HaveLen(1))
	g.Expect(spokes[0].Name).To(gomega.Equal("spoke-b"))
}

func TestBuildHubClientFromKubeconfig(t *testing.T) {
	g := gomega.NewWithT(t)
	path := writeKubeconfig(t, t.TempDir(), "hub.kubeconfig")
	c, err := buildHubClient(testScheme(t), false, path, "test")
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(c).NotTo(gomega.BeNil())
}

func TestBuildHubClientInClusterFailsOutsideCluster(t *testing.T) {
	g := gomega.NewWithT(t)
	_, err := buildHubClient(testScheme(t), true, "", "")
	g.Expect(err).To(gomega.HaveOccurred())
}

func TestMustLogger(t *testing.T) {
	g := gomega.NewWithT(t)
	g.Expect(mustLogger().GetSink()).NotTo(gomega.BeNil())
}

func TestRunFailsWithoutSpokes(t *testing.T) {
	g := gomega.NewWithT(t)
	err := run(context.Background(), runOptions{
		hubKubeconfig: writeKubeconfig(t, t.TempDir(), "hub.kubeconfig"),
		hubContext:    "test",
	})
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("at least one")))
}

func TestRunFailsOnBadHubKubeconfig(t *testing.T) {
	g := gomega.NewWithT(t)
	bad := filepath.Join(t.TempDir(), "bad")
	g.Expect(os.WriteFile(bad, []byte("nope"), 0o600)).To(gomega.Succeed())
	err := run(context.Background(), runOptions{
		hubKubeconfig:    bad,
		spokeKubeconfigs: stringList{writeKubeconfig(t, t.TempDir(), "spoke.kubeconfig")},
	})
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("hub client")))
}

func TestRunReachesSyncAgainstUnreachableAPI(t *testing.T) {
	g := gomega.NewWithT(t)
	dir := t.TempDir()
	err := run(context.Background(), runOptions{
		hubKubeconfig:     writeKubeconfig(t, dir, "hub.kubeconfig"),
		hubContext:        "test",
		hubID:             "hub-1",
		tenantSelector:    tenantsync.DefaultTenantSelector,
		spokeClusterQueue: tenantsync.DefaultSpokeClusterQueue,
		spokeKubeconfigs:  stringList{writeKubeconfig(t, dir, "spoke.kubeconfig")},
		spokeNames:        stringList{"spoke-a"},
	})
	// Clients build successfully; Sync fails on the first hub List (127.0.0.1:1).
	g.Expect(err).To(gomega.MatchError(tenantsync.ErrListHubTenants))
}

func TestFatalExits(t *testing.T) {
	g := gomega.NewWithT(t)
	prev := fatalExit
	defer func() { fatalExit = prev }()
	var code int
	fatalExit = func(c int) { code = c }
	fatal(fmt.Errorf("boom"))
	g.Expect(code).To(gomega.Equal(1))
}
