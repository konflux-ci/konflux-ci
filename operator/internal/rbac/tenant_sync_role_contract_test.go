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

package rbac

import (
	"testing"

	"github.com/konflux-ci/konflux-ci/operator/pkg/manifests"
)

const tenantSyncClusterRoleName = "tenant-sync"

func TestTenantSyncClusterRoleRegistrySecretContract(t *testing.T) {
	role, err := EmbeddedClusterRole(manifests.MultiKueueTenantSync, tenantSyncClusterRoleName)
	if err != nil {
		t.Fatalf("load tenant-sync ClusterRole: %v", err)
	}
	rules := role.Rules

	// Allowed: ImageRepository list (current + legacy), Secret get (#10842), and
	// Secret list (spoke kubeconfig discovery by label selector, #10818).
	for _, group := range []string{"konflux-ci.dev", "appstudio.redhat.com"} {
		req := AccessRequest{
			APIGroup: group,
			Resource: "imagerepositories",
			Verb:     "list",
			Name:     "any-ir",
		}
		if !RulesAllow(rules, req) {
			t.Errorf("tenant-sync must allow list imagerepositories in apiGroup %q", group)
		}
	}
	for _, verb := range []string{"get", "list"} {
		if !RulesAllow(rules, AccessRequest{
			APIGroup: "",
			Resource: "secrets",
			Verb:     verb,
			Name:     "comp-img-push",
		}) {
			t.Fatalf("tenant-sync must allow %s on secrets", verb)
		}
	}

	// Denied: unused ImageRepository get; Secret mutate (docs + CWE-250 boundary).
	for _, group := range []string{"konflux-ci.dev", "appstudio.redhat.com"} {
		req := AccessRequest{
			APIGroup: group,
			Resource: "imagerepositories",
			Verb:     "get",
			Name:     "any-ir",
		}
		if RulesAllow(rules, req) {
			t.Errorf("tenant-sync must not allow get imagerepositories in apiGroup %q", group)
		}
	}
	for _, verb := range []string{"create", "patch", "delete", "update", "watch"} {
		req := AccessRequest{
			APIGroup: "",
			Resource: "secrets",
			Verb:     verb,
			Name:     "comp-img-push",
		}
		if RulesAllow(rules, req) {
			t.Errorf("tenant-sync must not allow %s on secrets", verb)
		}
	}
}
