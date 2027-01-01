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

package integrationservice

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/konflux-ci/konflux-ci/operator/pkg/manifests"
)

const (
	integrationRunnerAggregateLabel = "rbac.konflux-ci.dev/aggregate-to-integration-runner"
	integrationRunnerShellName      = "konflux-integration-runner"
	integrationRunnerCoreName       = "konflux-integration-runner-core"
	integrationRunnerExtrasName     = "konflux-integration-runner-extras"
)

// API groups that only some environments provide. They belong in the extras fragment.
var integrationRunnerExtrasAPIGroups = []string{"eaas.konflux-ci.dev", "ci.openshift.org"}

var _ = Describe("integration runner ClusterRole aggregation", func() {
	It("keeps the aggregation shell out of the reconciled integration manifest", func() {
		roles := integrationRolesFromManifest()
		Expect(roles).NotTo(HaveKey(integrationRunnerShellName))

		for _, name := range []string{integrationRunnerCoreName, integrationRunnerExtrasName} {
			fragment, ok := roles[name]
			Expect(ok).To(BeTrue(), name)
			Expect(fragment.Labels).To(HaveKeyWithValue(integrationRunnerAggregateLabel, "true"))
			Expect(fragment.AggregationRule).To(BeNil())
		}
	})

	It("keeps environment-specific API groups out of the core fragment", func() {
		roles := integrationRolesFromManifest()
		coreGroups := apiGroupsOf(roles[integrationRunnerCoreName].Rules)
		extrasGroups := apiGroupsOf(roles[integrationRunnerExtrasName].Rules)

		for _, group := range integrationRunnerExtrasAPIGroups {
			Expect(coreGroups).NotTo(ContainElement(group))
			Expect(extrasGroups).To(ContainElement(group))
		}
	})

	It("installs konflux-integration-runner as an aggregation shell", func() {
		shell := loadIntegrationRunnerShell()
		Expect(shell.Name).To(Equal(integrationRunnerShellName))
		Expect(shell.Annotations).To(HaveKeyWithValue("argocd.argoproj.io/compare-options", "IgnoreExtraneous"))
		Expect(shell.Rules).To(BeEmpty())
		Expect(shell.AggregationRule).NotTo(BeNil())
		Expect(shell.AggregationRule.ClusterRoleSelectors).To(ConsistOf(metav1.LabelSelector{
			MatchLabels: map[string]string{integrationRunnerAggregateLabel: "true"},
		}))
	})

	It("selects both fragments and any additional fragment with the same label", func() {
		shell := loadIntegrationRunnerShell()
		Expect(shell.AggregationRule.ClusterRoleSelectors).To(HaveLen(1))
		selector, err := metav1.LabelSelectorAsSelector(&shell.AggregationRule.ClusterRoleSelectors[0])
		Expect(err).NotTo(HaveOccurred())

		roles := integrationRolesFromManifest()
		for _, name := range []string{integrationRunnerCoreName, integrationRunnerExtrasName} {
			Expect(selector.Matches(labels.Set(roles[name].Labels))).To(BeTrue(), name)
		}
		Expect(selector.Matches(labels.Set{
			integrationRunnerAggregateLabel: "true",
		})).To(BeTrue())
		Expect(selector.Matches(labels.Set{
			"rbac.konflux-ci.dev/aggregate-to-admin": "true",
		})).To(BeFalse())
	})
})

func integrationRolesFromManifest() map[string]rbacv1.ClusterRole {
	GinkgoHelper()
	content, err := manifests.GetManifest(manifests.Integration)
	Expect(err).NotTo(HaveOccurred())
	return clusterRolesFromYAML(content)
}

func clusterRolesFromYAML(content []byte) map[string]rbacv1.ClusterRole {
	GinkgoHelper()
	roles := map[string]rbacv1.ClusterRole{}
	reader := k8syaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(content)))
	for {
		doc, err := reader.Read()
		if err == io.EOF {
			break
		}
		Expect(err).NotTo(HaveOccurred())
		role := rbacv1.ClusterRole{}
		Expect(yaml.Unmarshal(doc, &role)).To(Succeed())
		if role.Kind != "ClusterRole" || role.Name == "" {
			continue
		}
		roles[role.Name] = role
	}
	return roles
}

func loadIntegrationRunnerShell() *rbacv1.ClusterRole {
	GinkgoHelper()
	_, filename, _, ok := runtime.Caller(0)
	Expect(ok).To(BeTrue())
	path := filepath.Join(filepath.Dir(filename), "..", "..", "..", "config", "default", "integration-rbac", "konflux_integration_runner_role.yaml")
	data, err := os.ReadFile(path)
	Expect(err).NotTo(HaveOccurred())
	shell := &rbacv1.ClusterRole{}
	Expect(yaml.Unmarshal(data, shell)).To(Succeed())
	return shell
}

func apiGroupsOf(rules []rbacv1.PolicyRule) []string {
	var groups []string
	for _, rule := range rules {
		groups = append(groups, rule.APIGroups...)
	}
	return groups
}
