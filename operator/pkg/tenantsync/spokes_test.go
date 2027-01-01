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

package tenantsync

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/onsi/gomega"
)

func TestListSpokeKubeconfigPaths(t *testing.T) {
	g := gomega.NewWithT(t)
	dir := t.TempDir()

	mustWrite := func(spoke string) {
		g.Expect(os.MkdirAll(filepath.Join(dir, spoke), 0o755)).To(gomega.Succeed())
		path := filepath.Join(dir, spoke, SpokeKubeconfigFileName)
		g.Expect(os.WriteFile(path, []byte("unused"), 0o600)).To(gomega.Succeed())
	}
	mustWrite("spoke-b")
	mustWrite("spoke-a")
	// Ignore non-dir files at the mount root.
	g.Expect(os.WriteFile(filepath.Join(dir, "readme.txt"), []byte("x"), 0o644)).To(gomega.Succeed())

	paths, err := ListSpokeKubeconfigPaths(dir)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(paths).To(gomega.Equal([]string{
		filepath.Join(dir, "spoke-a", SpokeKubeconfigFileName),
		filepath.Join(dir, "spoke-b", SpokeKubeconfigFileName),
	}))
}

func TestListSpokeKubeconfigPathsFailsWhenSpokeDirMissingFile(t *testing.T) {
	g := gomega.NewWithT(t)
	dir := t.TempDir()
	g.Expect(os.MkdirAll(filepath.Join(dir, "spoke-a"), 0o755)).To(gomega.Succeed())
	g.Expect(os.WriteFile(filepath.Join(dir, "spoke-a", SpokeKubeconfigFileName), []byte("x"), 0o600)).To(gomega.Succeed())
	g.Expect(os.MkdirAll(filepath.Join(dir, "broken-spoke"), 0o755)).To(gomega.Succeed())

	_, err := ListSpokeKubeconfigPaths(dir)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("broken-spoke")))
	g.Expect(err.Error()).To(gomega.ContainSubstring("missing"))
}

func TestListSpokeKubeconfigPathsFailsWhenKubeconfigIsDirectory(t *testing.T) {
	g := gomega.NewWithT(t)
	dir := t.TempDir()
	spoke := filepath.Join(dir, "spoke-a")
	g.Expect(os.MkdirAll(filepath.Join(spoke, SpokeKubeconfigFileName), 0o755)).To(gomega.Succeed())

	_, err := ListSpokeKubeconfigPaths(dir)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("is a directory")))
}

func TestSpokesFromKubeconfigDirRequiresEntries(t *testing.T) {
	g := gomega.NewWithT(t)
	_, err := SpokesFromKubeconfigDir(testScheme(t), t.TempDir())
	g.Expect(err).To(gomega.HaveOccurred())
	g.Expect(err.Error()).To(gomega.ContainSubstring("no spoke kubeconfigs"))
}

func TestListSpokeKubeconfigPathsMissingDir(t *testing.T) {
	g := gomega.NewWithT(t)
	_, err := ListSpokeKubeconfigPaths(filepath.Join(t.TempDir(), "missing"))
	g.Expect(err).To(gomega.HaveOccurred())
}

func TestClientFromKubeconfigBytesAndFile(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := testScheme(t)

	kubeconfig := []byte(`apiVersion: v1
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
`)
	c, err := ClientFromKubeconfigBytes(scheme, kubeconfig)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(c).NotTo(gomega.BeNil())

	path := filepath.Join(t.TempDir(), "kubeconfig")
	g.Expect(os.WriteFile(path, kubeconfig, 0o600)).To(gomega.Succeed())
	c2, err := ClientFromKubeconfigFile(scheme, path)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(c2).NotTo(gomega.BeNil())

	_, err = ClientFromKubeconfigBytes(scheme, []byte("not-yaml"))
	g.Expect(err).To(gomega.HaveOccurred())
	_, err = ClientFromKubeconfigFile(scheme, filepath.Join(t.TempDir(), "missing"))
	g.Expect(err).To(gomega.HaveOccurred())
}

func TestSpokesFromKubeconfigDir(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := testScheme(t)
	dir := t.TempDir()
	spokeDir := filepath.Join(dir, "spoke-a")
	g.Expect(os.MkdirAll(spokeDir, 0o755)).To(gomega.Succeed())
	kubeconfig := []byte(`apiVersion: v1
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
`)
	g.Expect(os.WriteFile(filepath.Join(spokeDir, SpokeKubeconfigFileName), kubeconfig, 0o600)).To(gomega.Succeed())

	spokes, err := SpokesFromKubeconfigDir(scheme, dir)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(spokes).To(gomega.HaveLen(1))
	g.Expect(spokes[0].Name).To(gomega.Equal("spoke-a"))
}

func TestInClusterClientFailsOutsideCluster(t *testing.T) {
	g := gomega.NewWithT(t)
	_, err := InClusterClient(testScheme(t))
	g.Expect(err).To(gomega.HaveOccurred())
}

func TestValidateSpokeName(t *testing.T) {
	for _, tc := range []struct {
		name    string
		wantErr bool
	}{
		{"spoke-a", false},
		{"spoke-b", false},
		{"a", false},
		{"a-b-c", false},
		{"", true},                       // empty
		{"A-B", true},                    // uppercase
		{"spoke/a", true},                // slash
		{"spoke.a", true},                // dot
		{"-leading", true},               // leading dash
		{"trailing-", true},              // trailing dash
		{string(make([]byte, 58)), true}, // exceeds 57 chars
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			err := validateSpokeName(tc.name)
			if tc.wantErr {
				g.Expect(err).To(gomega.HaveOccurred(), "expected error for %q", tc.name)
			} else {
				g.Expect(err).NotTo(gomega.HaveOccurred(), "unexpected error for %q", tc.name)
			}
		})
	}
}
