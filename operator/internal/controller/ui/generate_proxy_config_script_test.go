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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("generate-proxy-config.sh", func() {
	var (
		scriptDir string
		templates string
		snippets  string
		staticDir string
		serviceCA string
	)

	BeforeEach(func() {
		scriptDir = proxyConfigScriptDir()
		root := GinkgoT().TempDir()
		templates = filepath.Join(root, "templates")
		snippets = filepath.Join(root, "snippets")
		staticDir = filepath.Join(root, "static")
		serviceCA = filepath.Join(root, "missing-service-ca.crt")
		Expect(os.MkdirAll(templates, 0o755)).To(Succeed())
		Expect(os.MkdirAll(snippets, 0o755)).To(Succeed())
		Expect(os.MkdirAll(staticDir, 0o755)).To(Succeed())
		for _, name := range []string{"tekton-results.caddy", "kite.caddy", "kubearchive.caddy", "watson.caddy"} {
			source, err := os.ReadFile(filepath.Join(scriptDir, name))
			Expect(err).NotTo(HaveOccurred())
			Expect(os.WriteFile(filepath.Join(templates, name), source, 0o644)).To(Succeed())
		}
	})

	It("replaces accepted hostnames in the Caddy templates", func() {
		By("running the script with accepted hostnames")
		out, err := runProxyConfigScript(scriptDir, map[string]string{
			"TEMPLATES_DIR":           templates,
			"SNIPPETS_DIR":            snippets,
			"SERVICE_CA_PATH":         serviceCA,
			"STATIC_DIR":              staticDir,
			"TEKTON_RESULTS_HOSTNAME": "tekton-results.example.svc.",
			"KITE_ENABLED":            "true",
			"KITE_HOSTNAME":           "kite.example.svc:8443",
			"KUBEARCHIVE_ENABLED":     "true",
			"KUBEARCHIVE_HOSTNAME":    "archive.example.svc",
			"WATSON_ENABLED":          "true",
			"WATSON_HOSTNAME":         "watson.example.com",
		})
		Expect(err).NotTo(HaveOccurred(), string(out))

		By("replacing the Tekton Results placeholder, including a trailing dot")
		tekton := readSnippet(snippets, "tekton-results.caddy")
		Expect(tekton).To(ContainSubstring("https://tekton-results.example.svc.:8080"))
		Expect(tekton).NotTo(ContainSubstring("__TEKTON_RESULTS_HOSTNAME__"))

		By("replacing the Kite placeholder, including its port")
		kite := readSnippet(snippets, "kite.caddy")
		Expect(kite).To(ContainSubstring("https://kite.example.svc:8443"))
		Expect(kite).NotTo(ContainSubstring("__KITE_HOSTNAME__"))

		By("replacing the KubeArchive placeholder")
		archive := readSnippet(snippets, "kubearchive.caddy")
		Expect(archive).To(ContainSubstring("https://archive.example.svc:8081"))
		Expect(archive).NotTo(ContainSubstring("__KUBEARCHIVE_HOSTNAME__"))

		By("replacing both Watson placeholders")
		watson := readSnippet(snippets, "watson.caddy")
		Expect(watson).To(ContainSubstring("https://watson.example.com"))
		Expect(watson).To(ContainSubstring("header_up Host watson.example.com"))
		Expect(watson).NotTo(ContainSubstring("__WATSON_HOST__"))
	})

	It("renders a Tekton Results hostname without a trailing dot", func() {
		By("running the script with a hostname that has no trailing dot")
		out, err := runProxyConfigScript(scriptDir, map[string]string{
			"TEMPLATES_DIR":           templates,
			"SNIPPETS_DIR":            snippets,
			"SERVICE_CA_PATH":         serviceCA,
			"STATIC_DIR":              staticDir,
			"TEKTON_RESULTS_HOSTNAME": "tekton-results.example.svc",
		})
		Expect(err).NotTo(HaveOccurred(), string(out))

		By("appending the template port after the hostname")
		tekton := readSnippet(snippets, "tekton-results.caddy")
		Expect(tekton).To(ContainSubstring("https://tekton-results.example.svc:8080"))
		Expect(tekton).NotTo(ContainSubstring("https://tekton-results.example.svc.:8080"))
		Expect(tekton).NotTo(ContainSubstring("__TEKTON_RESULTS_HOSTNAME__"))
	})

	DescribeTable("selects KubeArchive TLS trust",
		func(configureDedicatedCA bool, dedicatedBundle []byte, withServiceCA bool, wantBundle string, wantErr bool) {
			caDir := filepath.Dir(serviceCA)
			dedicatedCA := filepath.Join(caDir, "kubearchive-ca.crt")
			serviceCAPath := filepath.Join(caDir, "service-ca.crt")
			if dedicatedBundle != nil {
				Expect(os.WriteFile(dedicatedCA, dedicatedBundle, 0o644)).To(Succeed())
			}
			if withServiceCA {
				Expect(os.WriteFile(serviceCAPath, []byte("service-ca"), 0o644)).To(Succeed())
			}
			env := map[string]string{
				"TEMPLATES_DIR":           templates,
				"SNIPPETS_DIR":            snippets,
				"SERVICE_CA_PATH":         serviceCAPath,
				"STATIC_DIR":              staticDir,
				"TEKTON_RESULTS_HOSTNAME": "tekton-results.example.svc",
				"KUBEARCHIVE_ENABLED":     "true",
			}
			if configureDedicatedCA {
				env["KUBEARCHIVE_CA_PATH"] = dedicatedCA
			}
			out, err := runProxyConfigScript(scriptDir, env)
			if wantErr {
				Expect(err).To(HaveOccurred())
				Expect(string(out)).To(ContainSubstring("configured CA bundle is missing or empty"))
				Expect(filepath.Join(snippets, "kubearchive-tls.conf")).NotTo(BeAnExistingFile())
				return
			}
			Expect(err).NotTo(HaveOccurred(), string(out))
			wantTLS := "tls_insecure_skip_verify"
			if wantBundle != "" {
				wantTLS = "tls_trust_pool file " + filepath.Join(caDir, wantBundle)
			}
			Expect(readSnippet(snippets, "kubearchive-tls.conf")).To(Equal("transport http {\n    " + wantTLS + "\n}\n"))
		},
		Entry("prefers the selected dedicated CA", true, []byte("dedicated-ca"), true, "kubearchive-ca.crt", false),
		Entry("uses the service CA without a configured dedicated CA", false, nil, true, "service-ca.crt", false),
		Entry("uses the fallback without either CA", false, nil, false, "", false),
		Entry("fails when the selected bundle is missing", true, nil, true, "", true),
		Entry("fails when the selected bundle is empty", true, []byte{}, true, "", true),
	)

	DescribeTable("selects Tekton Results TLS trust",
		func(configureDedicatedCA bool, dedicatedBundle []byte, withServiceCA bool, wantBundle string, wantErr bool) {
			caDir := filepath.Dir(serviceCA)
			dedicatedCA := filepath.Join(caDir, "tekton-results-ca.crt")
			serviceCAPath := filepath.Join(caDir, "service-ca.crt")
			if dedicatedBundle != nil {
				Expect(os.WriteFile(dedicatedCA, dedicatedBundle, 0o644)).To(Succeed())
			}
			if withServiceCA {
				Expect(os.WriteFile(serviceCAPath, []byte("service-ca"), 0o644)).To(Succeed())
			}
			env := map[string]string{
				"TEMPLATES_DIR":           templates,
				"SNIPPETS_DIR":            snippets,
				"SERVICE_CA_PATH":         serviceCAPath,
				"STATIC_DIR":              staticDir,
				"TEKTON_RESULTS_HOSTNAME": "tekton-results.example.svc",
			}
			if configureDedicatedCA {
				env["TEKTON_RESULTS_CA_PATH"] = dedicatedCA
			}
			out, err := runProxyConfigScript(scriptDir, env)
			if wantErr {
				Expect(err).To(HaveOccurred())
				Expect(string(out)).To(ContainSubstring("configured CA bundle is missing or empty"))
				Expect(filepath.Join(snippets, "tekton-results-tls.conf")).NotTo(BeAnExistingFile())
				return
			}
			Expect(err).NotTo(HaveOccurred(), string(out))
			wantTLS := "tls_insecure_skip_verify"
			if wantBundle != "" {
				wantTLS = "tls_trust_pool file " + filepath.Join(caDir, wantBundle)
			}
			Expect(readSnippet(snippets, "tekton-results-tls.conf")).To(Equal("transport http {\n    " + wantTLS + "\n}\n"))
		},
		Entry("prefers the selected dedicated CA", true, []byte("dedicated-ca"), true, "tekton-results-ca.crt", false),
		Entry("uses the service CA without a configured dedicated CA", false, nil, true, "service-ca.crt", false),
		Entry("uses the fallback without either CA", false, nil, false, "", false),
		Entry("fails when the selected bundle is missing", true, nil, true, "", true),
		Entry("fails when the selected bundle is empty", true, []byte{}, true, "", true),
	)

	DescribeTable("selects Kite TLS trust",
		func(configureDedicatedCA bool, dedicatedBundle []byte, withServiceCA bool, wantBundle string, wantErr bool) {
			caDir := filepath.Dir(serviceCA)
			dedicatedCA := filepath.Join(caDir, "kite-ca.crt")
			serviceCAPath := filepath.Join(caDir, "service-ca.crt")
			if dedicatedBundle != nil {
				Expect(os.WriteFile(dedicatedCA, dedicatedBundle, 0o644)).To(Succeed())
			}
			if withServiceCA {
				Expect(os.WriteFile(serviceCAPath, []byte("service-ca"), 0o644)).To(Succeed())
			}
			env := map[string]string{
				"TEMPLATES_DIR":           templates,
				"SNIPPETS_DIR":            snippets,
				"SERVICE_CA_PATH":         serviceCAPath,
				"STATIC_DIR":              staticDir,
				"TEKTON_RESULTS_HOSTNAME": "tekton-results.example.svc",
				"KITE_ENABLED":            "true",
			}
			if configureDedicatedCA {
				env["KITE_CA_PATH"] = dedicatedCA
			}
			out, err := runProxyConfigScript(scriptDir, env)
			if wantErr {
				Expect(err).To(HaveOccurred())
				Expect(string(out)).To(ContainSubstring("configured CA bundle is missing or empty"))
				Expect(filepath.Join(snippets, "kite-tls.conf")).NotTo(BeAnExistingFile())
				return
			}
			Expect(err).NotTo(HaveOccurred(), string(out))
			wantTLS := "tls_insecure_skip_verify"
			if wantBundle != "" {
				wantTLS = "tls_trust_pool file " + filepath.Join(caDir, wantBundle)
			}
			Expect(readSnippet(snippets, "kite-tls.conf")).To(Equal("transport http {\n    " + wantTLS + "\n}\n"))
		},
		Entry("prefers the selected dedicated CA", true, []byte("dedicated-ca"), true, "kite-ca.crt", false),
		Entry("uses the service CA without a configured dedicated CA", false, nil, true, "service-ca.crt", false),
		Entry("uses the fallback without either CA", false, nil, false, "", false),
		Entry("fails when the selected bundle is missing", true, nil, true, "", true),
		Entry("fails when the selected bundle is empty", true, []byte{}, true, "", true),
	)

	// A shared snippet meant enabling one route could point another at a pool
	// that cannot verify it.
	It("writes no shared backend trust snippet", func() {
		By("running the script with every route enabled")
		out, err := runProxyConfigScript(scriptDir, map[string]string{
			"TEMPLATES_DIR":           templates,
			"SNIPPETS_DIR":            snippets,
			"SERVICE_CA_PATH":         serviceCA,
			"STATIC_DIR":              staticDir,
			"TEKTON_RESULTS_HOSTNAME": "tekton-results.example.svc",
			"KITE_ENABLED":            "true",
			"KUBEARCHIVE_ENABLED":     "true",
		})
		Expect(err).NotTo(HaveOccurred(), string(out))

		By("giving each route its own snippet and none a shared one")
		Expect(filepath.Join(snippets, "backend-tls.conf")).NotTo(BeAnExistingFile())
		for _, name := range []string{"tekton-results-tls.conf", "kite-tls.conf", "kubearchive-tls.conf"} {
			Expect(filepath.Join(snippets, name)).To(BeAnExistingFile())
		}

		By("leaving no route importing the removed snippet")
		for _, name := range []string{"tekton-results.caddy", "kite.caddy", "kubearchive.caddy"} {
			Expect(readSnippet(snippets, name)).NotTo(ContainSubstring("backend-tls.conf"))
		}
	})

	It("points the Tekton Results route at its own trust snippet", func() {
		By("running the script with the route resolved")
		out, err := runProxyConfigScript(scriptDir, map[string]string{
			"TEMPLATES_DIR":           templates,
			"SNIPPETS_DIR":            snippets,
			"SERVICE_CA_PATH":         serviceCA,
			"STATIC_DIR":              staticDir,
			"TEKTON_RESULTS_HOSTNAME": "tekton-results.example.svc",
		})
		Expect(err).NotTo(HaveOccurred(), string(out))

		By("importing the per-route snippet rather than the shared one")
		tekton := readSnippet(snippets, "tekton-results.caddy")
		Expect(tekton).To(ContainSubstring("import /mnt/caddy-snippets/tekton-results-tls.conf"))
		Expect(tekton).NotTo(ContainSubstring("import /mnt/caddy-snippets/backend-tls.conf"))
	})

	DescribeTable("treats the dotted Watson default as the external host",
		func(withServiceCA bool) {
			serviceCAPath := serviceCA
			if withServiceCA {
				By("mounting a service CA")
				serviceCAPath = filepath.Join(filepath.Dir(serviceCA), "service-ca.crt")
				Expect(os.WriteFile(serviceCAPath, []byte("test-ca"), 0o644)).To(Succeed())
			}

			By("running the script with the default Watson host and a trailing dot")
			const configured = "api.us-east.assistant.watson.cloud.ibm.com."
			const sni = "api.us-east.assistant.watson.cloud.ibm.com"
			out, err := runProxyConfigScript(scriptDir, map[string]string{
				"TEMPLATES_DIR":           templates,
				"SNIPPETS_DIR":            snippets,
				"SERVICE_CA_PATH":         serviceCAPath,
				"STATIC_DIR":              staticDir,
				"TEKTON_RESULTS_HOSTNAME": "tekton-results.example.svc",
				"WATSON_ENABLED":          "true",
				"WATSON_HOSTNAME":         configured,
			})
			Expect(err).NotTo(HaveOccurred(), string(out))

			By("keeping the configured hostname in the route")
			watson := readSnippet(snippets, "watson.caddy")
			Expect(watson).To(ContainSubstring("https://" + configured))
			Expect(watson).To(ContainSubstring("header_up Host " + configured))

			By("using system roots and the undotted SNI")
			tls := readSnippet(snippets, "watson-tls.conf")
			Expect(tls).To(ContainSubstring("tls_server_name " + sni + "\n"))
			Expect(tls).NotTo(ContainSubstring("tls_server_name " + configured))
			Expect(tls).NotTo(ContainSubstring("tls_trust_pool"))
			Expect(tls).NotTo(ContainSubstring("tls_insecure_skip_verify"))
		},
		Entry("without a service CA", false),
		Entry("with a service CA", true),
	)

	DescribeTable("selects Watson TLS trust for an overridden hostname",
		func(serviceCABundle []byte, expectServiceCA bool) {
			serviceCAPath := serviceCA
			if serviceCABundle != nil {
				serviceCAPath = filepath.Join(filepath.Dir(serviceCA), "service-ca.crt")
				Expect(os.WriteFile(serviceCAPath, serviceCABundle, 0o644)).To(Succeed())
			}

			out, err := runProxyConfigScript(scriptDir, map[string]string{
				"TEMPLATES_DIR":           templates,
				"SNIPPETS_DIR":            snippets,
				"SERVICE_CA_PATH":         serviceCAPath,
				"STATIC_DIR":              staticDir,
				"TEKTON_RESULTS_HOSTNAME": "tekton-results.example.svc",
				"WATSON_ENABLED":          "true",
				"WATSON_HOSTNAME":         "watson.internal.svc",
			})
			Expect(err).NotTo(HaveOccurred(), string(out))

			tls := readSnippet(snippets, "watson-tls.conf")
			if expectServiceCA {
				Expect(tls).To(Equal("transport http {\n    tls_trust_pool file " + serviceCAPath + "\n}\n"))
				Expect(string(out)).NotTo(ContainSubstring("WARNING:"))
				return
			}
			Expect(tls).To(Equal("transport http {\n    tls_insecure_skip_verify\n}\n"))
			Expect(string(out)).To(ContainSubstring("WARNING: no service CA, watson TLS verification disabled"))
		},
		Entry("uses the service CA when non-empty", []byte("service-ca"), true),
		Entry("falls back with warning when the service CA is empty", []byte{}, false),
		Entry("falls back with warning when the service CA is missing", nil, false),
	)

	DescribeTable("rejects a hostname that is not a DNS name",
		func(endpointEnv map[string]string, variable, rejected string, unwritten []string) {
			By("running the script with a hostname that is not a DNS name")
			env := map[string]string{
				"TEMPLATES_DIR":   templates,
				"SNIPPETS_DIR":    snippets,
				"SERVICE_CA_PATH": serviceCA,
				"STATIC_DIR":      staticDir,
			}
			for key, value := range endpointEnv {
				env[key] = value
			}
			out, err := runProxyConfigScript(scriptDir, env)
			Expect(err).To(HaveOccurred())
			Expect(string(out)).To(ContainSubstring("invalid " + variable))
			Expect(string(out)).NotTo(ContainSubstring(rejected))

			By("leaving that endpoint's snippets unwritten")
			for _, name := range unwritten {
				_, statErr := os.Stat(filepath.Join(snippets, name))
				Expect(os.IsNotExist(statErr)).To(BeTrue(), name)
			}
		},
		Entry("Tekton Results with a slash", map[string]string{
			"TEKTON_RESULTS_HOSTNAME": "results.example/extra",
		}, "TEKTON_RESULTS_HOSTNAME", "results.example/extra", []string{"tekton-results.caddy"}),
		Entry("Tekton Results with a space", map[string]string{
			"TEKTON_RESULTS_HOSTNAME": "results.example com",
		}, "TEKTON_RESULTS_HOSTNAME", "results.example com", []string{"tekton-results.caddy"}),
		Entry("Tekton Results with a quote", map[string]string{
			"TEKTON_RESULTS_HOSTNAME": "results.example\"x",
		}, "TEKTON_RESULTS_HOSTNAME", "results.example\"x", []string{"tekton-results.caddy"}),
		Entry("Tekton Results with a backslash", map[string]string{
			"TEKTON_RESULTS_HOSTNAME": "results.example\\nbad",
		}, "TEKTON_RESULTS_HOSTNAME", "results.example\\nbad", []string{"tekton-results.caddy"}),
		Entry("Tekton Results with a newline", map[string]string{
			"TEKTON_RESULTS_HOSTNAME": "results.example\nbad",
		}, "TEKTON_RESULTS_HOSTNAME", "results.example\nbad", []string{"tekton-results.caddy"}),
		Entry("Kite", map[string]string{
			"TEKTON_RESULTS_HOSTNAME": "tekton-results.example.svc",
			"KITE_ENABLED":            "true",
			"KITE_HOSTNAME":           "kite.example/extra",
		}, "KITE_HOSTNAME", "kite.example/extra", []string{"kite.caddy"}),
		Entry("KubeArchive", map[string]string{
			"TEKTON_RESULTS_HOSTNAME": "tekton-results.example.svc",
			"KUBEARCHIVE_ENABLED":     "true",
			"KUBEARCHIVE_HOSTNAME":    "archive.example/extra",
		}, "KUBEARCHIVE_HOSTNAME", "archive.example/extra", []string{"kubearchive.caddy"}),
		Entry("Watson", map[string]string{
			"TEKTON_RESULTS_HOSTNAME": "tekton-results.example.svc",
			"WATSON_ENABLED":          "true",
			"WATSON_HOSTNAME":         "watson.example/extra",
		}, "WATSON_HOSTNAME", "watson.example/extra", []string{"watson.caddy", "watson-tls.conf"}),
		Entry("Tekton Results with consecutive dots", map[string]string{
			"TEKTON_RESULTS_HOSTNAME": "results..example.com",
		}, "TEKTON_RESULTS_HOSTNAME", "results..example.com", []string{"tekton-results.caddy"}),
		Entry("Tekton Results label starting with a hyphen", map[string]string{
			"TEKTON_RESULTS_HOSTNAME": "-results.example.com",
		}, "TEKTON_RESULTS_HOSTNAME", "-results.example.com", []string{"tekton-results.caddy"}),
		Entry("Tekton Results label ending with a hyphen", map[string]string{
			"TEKTON_RESULTS_HOSTNAME": "results-.example.com",
		}, "TEKTON_RESULTS_HOSTNAME", "results-.example.com", []string{"tekton-results.caddy"}),
		Entry("Tekton Results label longer than 63 characters", map[string]string{
			"TEKTON_RESULTS_HOSTNAME": strings.Repeat("a", 64) + ".example.com",
		}, "TEKTON_RESULTS_HOSTNAME", strings.Repeat("a", 64)+".example.com", []string{"tekton-results.caddy"}),
		Entry("Tekton Results with an underscore", map[string]string{
			"TEKTON_RESULTS_HOSTNAME": "results_example.com",
		}, "TEKTON_RESULTS_HOSTNAME", "results_example.com", []string{"tekton-results.caddy"}),
		Entry("Tekton Results with port zero", map[string]string{
			"TEKTON_RESULTS_HOSTNAME": "results.example.com:0",
		}, "TEKTON_RESULTS_HOSTNAME", "results.example.com:0", []string{"tekton-results.caddy"}),
		Entry("Kite with port above 65535", map[string]string{
			"TEKTON_RESULTS_HOSTNAME": "tekton-results.example.svc",
			"KITE_ENABLED":            "true",
			"KITE_HOSTNAME":           "kite.example.com:99999",
		}, "KITE_HOSTNAME", "kite.example.com:99999", []string{"kite.caddy"}),
	)
})

func proxyConfigScriptDir() string {
	_, file, _, ok := runtime.Caller(0)
	Expect(ok).To(BeTrue())
	return filepath.Join(filepath.Dir(file), "../../../upstream-kustomizations/ui/core/proxy")
}

func runProxyConfigScript(scriptDir string, extra map[string]string) ([]byte, error) {
	cmd := exec.Command("bash", filepath.Join(scriptDir, "generate-proxy-config.sh")) //nolint:gosec // G204: in-repo script path
	cmd.Env = proxyConfigScriptEnv(extra)
	return cmd.CombinedOutput()
}

func proxyConfigScriptEnv(extra map[string]string) []string {
	env := make([]string, 0, 1+len(extra))
	env = append(env, "PATH="+getentStubDir()+string(os.PathListSeparator)+os.Getenv("PATH"))
	for key, value := range extra {
		env = append(env, key+"="+value)
	}
	return env
}

// getentStubDir returns a directory with a getent that finds no hosts, so the
// specs don't depend on the host's getent (macOS has none).
func getentStubDir() string {
	dir := GinkgoT().TempDir()
	stub := filepath.Join(dir, "getent")
	Expect(os.WriteFile(stub, []byte("#!/bin/sh\nexit 2\n"), 0o700)).To(Succeed())
	return dir
}

func readSnippet(dir, name string) string {
	content, err := os.ReadFile(filepath.Join(dir, name))
	Expect(err).NotTo(HaveOccurred())
	return string(content)
}
