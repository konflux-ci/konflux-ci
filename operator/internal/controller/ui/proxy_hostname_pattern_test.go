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

package ui

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestGenerateProxyConfigRejectsInvalidProxyHostnames covers the DNS label and
// port rules that proxy_hostname_pattern enforces in generate-proxy-config.sh.
// A value that the shell accepts reaches the Caddyfile, so the script is the
// surface that has to reject it.
func TestGenerateProxyConfigRejectsInvalidProxyHostnames(t *testing.T) {
	scriptDir := proxyHostnameScriptDir(t)

	cases := []struct {
		name     string
		variable string
		value    string
		extra    map[string]string
	}{
		{
			name:     "consecutive dots",
			variable: "TEKTON_RESULTS_HOSTNAME",
			value:    "results..example.com",
		},
		{
			name:     "label starting with a hyphen",
			variable: "TEKTON_RESULTS_HOSTNAME",
			value:    "-results.example.com",
		},
		{
			name:     "label longer than 63 characters",
			variable: "TEKTON_RESULTS_HOSTNAME",
			value:    strings.Repeat("a", 64) + ".example.com",
		},
		{
			name:     "underscore in a label",
			variable: "TEKTON_RESULTS_HOSTNAME",
			value:    "results_example.com",
		},
		{
			name:     "port zero",
			variable: "TEKTON_RESULTS_HOSTNAME",
			value:    "results.example.com:0",
		},
		{
			name:     "port above 65535",
			variable: "KITE_HOSTNAME",
			value:    "kite.example.com:99999",
			extra: map[string]string{
				"KITE_ENABLED":            "true",
				"TEKTON_RESULTS_HOSTNAME": "results.example.svc",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			templates := filepath.Join(root, "templates")
			snippets := filepath.Join(root, "snippets")
			staticDir := filepath.Join(root, "static")
			binDir := filepath.Join(root, "bin")
			for _, dir := range []string{templates, snippets, staticDir, binDir} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatalf("creating %s: %v", dir, err)
				}
			}
			copyProxyTemplates(t, scriptDir, templates)
			writeGetentStub(t, binDir)

			env := []string{
				"PATH=" + binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
				"TEMPLATES_DIR=" + templates,
				"SNIPPETS_DIR=" + snippets,
				"STATIC_DIR=" + staticDir,
				"SERVICE_CA_PATH=" + filepath.Join(root, "missing-service-ca.crt"),
			}
			for key, value := range tc.extra {
				env = append(env, key+"="+value)
			}
			if _, set := tc.extra[tc.variable]; !set {
				env = append(env, tc.variable+"="+tc.value)
			}

			cmd := exec.Command("bash", filepath.Join(scriptDir, "generate-proxy-config.sh")) //nolint:gosec // G204: in-repo script path
			cmd.Env = env
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("script accepted %q for %s, want it rejected", tc.value, tc.variable)
			}
			if !strings.Contains(string(out), "invalid "+tc.variable) {
				t.Fatalf("output does not report invalid %s: %s", tc.variable, out)
			}
			if strings.Contains(string(out), tc.value) {
				t.Fatalf("output echoes the rejected value: %s", out)
			}
		})
	}
}

func copyProxyTemplates(t *testing.T, scriptDir, dest string) {
	t.Helper()
	entries, err := os.ReadDir(scriptDir)
	if err != nil {
		t.Fatalf("reading %s: %v", scriptDir, err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".caddy") {
			continue
		}
		content, err := os.ReadFile(filepath.Join(scriptDir, entry.Name()))
		if err != nil {
			t.Fatalf("reading %s: %v", entry.Name(), err)
		}
		if err := os.WriteFile(filepath.Join(dest, entry.Name()), content, 0o644); err != nil {
			t.Fatalf("writing %s: %v", entry.Name(), err)
		}
	}
}

// writeGetentStub installs a getent that resolves nothing, so the test does not
// depend on the host's resolver.
func writeGetentStub(t *testing.T, binDir string) {
	t.Helper()
	stub := filepath.Join(binDir, "getent")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 2\n"), 0o700); err != nil {
		t.Fatalf("writing getent stub: %v", err)
	}
}

func proxyHostnameScriptDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the test file")
	}
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "upstream-kustomizations", "ui", "core", "proxy")
}
