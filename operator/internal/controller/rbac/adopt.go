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
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/constant"
	"github.com/konflux-ci/konflux-ci/operator/pkg/manifests"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tracking"
)

const (
	legacyBuildServiceKind       = "KonfluxBuildService"
	legacyIntegrationServiceKind = "KonfluxIntegrationService"
)

// legacyControllerOwner is a controller ownerRef that previously claimed a
// resource now owned by KonfluxRBAC (Build Service / Integration Service).
type legacyControllerOwner struct {
	Kind      string
	Name      string
	Component string // prior konflux.konflux-ci.dev/component label on the child
}

// migratableRunnerDeps lists objects moved into KonfluxRBAC and the only legacy
// controller owners we will strip during upgrade adoption. Unknown controller
// owners are rejected (fail closed) rather than adopted or left to dual-owner SSA.
var migratableRunnerDeps = map[string]legacyControllerOwner{
	"appstudio-pipelines-runner": {
		Kind:      legacyBuildServiceKind,
		Name:      "konflux-build-service",
		Component: string(manifests.BuildService),
	},
	"konflux-integration-runner": {
		Kind:      legacyIntegrationServiceKind,
		Name:      "konflux-integration-service",
		Component: string(manifests.Integration),
	},
	"appstudio-pipelines-scc": {
		Kind:      legacyBuildServiceKind,
		Name:      "konflux-build-service",
		Component: string(manifests.BuildService),
	},
}

// releaseLegacyControllerOwner drops allowlisted Build/Integration controller
// ownerRefs (and stale same-name KonfluxRBAC controller refs) so ApplyOwned can
// set the live KonfluxRBAC as the sole controller. Needed on upgrade: ApplyOwned
// SSA-merges ownerReferences by uid and would otherwise create two
// controller:true refs, which the API rejects.
//
// Operator rollout note: the manager runs with --leader-elect=false (leader
// election caused downtime) and a RollingUpdate strategy, so an old binary that
// still embeds these objects can briefly reassert a legacy controller owner
// while the new RBAC controller strips it. Expect short-lived ownerReference
// flapping and possible Ready=False churn until the old pod exits; once only
// the new manager runs, adoption converges to a sole KonfluxRBAC controller.
//
// Non-migratable objects are a no-op. Missing objects are a no-op. An unexpected
// controller owner returns an error. Legacy Build/Integration refs must match
// APIVersion, the prior component label, and (when the legacy CR still exists)
// that CR's UID.
func releaseLegacyControllerOwner(ctx context.Context, c client.Client, owner client.Object, obj client.Object) error {
	expected, ok := migratableRunnerDeps[obj.GetName()]
	if !ok {
		return nil
	}
	if owner == nil {
		return fmt.Errorf("refuse to adopt %s (%s): live KonfluxRBAC owner is required",
			obj.GetName(), tracking.GetKind(obj))
	}

	live := obj.DeepCopyObject().(client.Object)
	if err := c.Get(ctx, client.ObjectKeyFromObject(obj), live); err != nil {
		return client.IgnoreNotFound(err)
	}

	kept, stripped, err := stripLegacyControllerOwnerRefs(live.GetOwnerReferences(), expected, owner)
	if err != nil {
		return fmt.Errorf("refuse to adopt %s (%s): %w", obj.GetName(), tracking.GetKind(obj), err)
	}
	if len(stripped) == 0 {
		return nil
	}

	if err := validateStrippedLegacyOwners(ctx, c, live, expected, stripped); err != nil {
		return fmt.Errorf("refuse to adopt %s (%s): %w", obj.GetName(), tracking.GetKind(obj), err)
	}

	original := live.DeepCopyObject().(client.Object)
	live.SetOwnerReferences(kept)
	if err := c.Patch(ctx, live, client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})); err != nil {
		return fmt.Errorf("failed to release legacy controller ownerRef on %s (%s): %w",
			obj.GetName(), tracking.GetKind(obj), err)
	}
	logf.FromContext(ctx).Info("Released legacy controller ownerRef for KonfluxRBAC adoption",
		"name", obj.GetName(),
		"kind", tracking.GetKind(obj),
		"releasedKind", stripped[0].Kind,
		"releasedName", stripped[0].Name,
		"releasedUID", stripped[0].UID,
	)
	return nil
}

// stripLegacyControllerOwnerRefs keeps non-controller refs and a controller ref
// that matches the live KonfluxRBAC owner (kind, name, UID, APIVersion). It
// strips the expected legacy Build/Integration controller (APIVersion must match)
// and any stale same-name KonfluxRBAC controller (e.g. after CR recreate with a
// new UID). Any other controller:true ref is an error.
func stripLegacyControllerOwnerRefs(
	refs []metav1.OwnerReference,
	expected legacyControllerOwner,
	owner client.Object,
) (kept, stripped []metav1.OwnerReference, err error) {
	for _, ref := range refs {
		if ref.Controller == nil || !*ref.Controller {
			kept = append(kept, ref)
			continue
		}
		if isLiveKonfluxRBACController(ref, owner) {
			kept = append(kept, ref)
			continue
		}
		// Stale KonfluxRBAC controller from a previous CR incarnation.
		if ref.Kind == crKind && ref.Name == CRName {
			stripped = append(stripped, ref)
			continue
		}
		if ref.Kind == expected.Kind && ref.Name == expected.Name {
			if ref.APIVersion != konfluxv1alpha1.GroupVersion.String() {
				return nil, nil, fmt.Errorf("legacy controller owner %s/%s has APIVersion %q, want %s",
					ref.Kind, ref.Name, ref.APIVersion, konfluxv1alpha1.GroupVersion.String())
			}
			stripped = append(stripped, ref)
			continue
		}
		return nil, nil, fmt.Errorf("unexpected controller owner %s/%s (expected %s/%s or live %s/%s)",
			ref.Kind, ref.Name, expected.Kind, expected.Name, crKind, CRName)
	}
	return kept, stripped, nil
}

func isLiveKonfluxRBACController(ref metav1.OwnerReference, owner client.Object) bool {
	if owner == nil || ref.Controller == nil || !*ref.Controller {
		return false
	}
	if ref.Kind != crKind || ref.Name != owner.GetName() || ref.UID != owner.GetUID() {
		return false
	}
	// OwnerRefs from SetControllerReference use the group's Version; require the
	// same APIVersion when present so a mismatched GV is not treated as live.
	if ref.APIVersion != "" && ref.APIVersion != konfluxv1alpha1.GroupVersion.String() {
		return false
	}
	return true
}

// validateStrippedLegacyOwners enforces migration-contract checks for any
// Build/Integration controller refs being released: prior component label on the
// child, and UID match against the live legacy CR when it still exists.
func validateStrippedLegacyOwners(
	ctx context.Context,
	c client.Client,
	live client.Object,
	expected legacyControllerOwner,
	stripped []metav1.OwnerReference,
) error {
	var legacyRefs []metav1.OwnerReference
	for _, ref := range stripped {
		if ref.Kind == expected.Kind && ref.Name == expected.Name {
			legacyRefs = append(legacyRefs, ref)
		}
	}
	if len(legacyRefs) == 0 {
		return nil
	}

	if expected.Component != "" {
		got := ""
		if labels := live.GetLabels(); labels != nil {
			got = labels[constant.KonfluxComponentLabel]
		}
		if got != expected.Component {
			return fmt.Errorf("component label %q, want %q", got, expected.Component)
		}
	}

	for _, ref := range legacyRefs {
		if err := validateLegacyOwnerUID(ctx, c, ref, expected); err != nil {
			return err
		}
	}
	return nil
}

func validateLegacyOwnerUID(
	ctx context.Context,
	c client.Client,
	ref metav1.OwnerReference,
	expected legacyControllerOwner,
) error {
	legacy, err := newLegacyOwnerObject(expected.Kind)
	if err != nil {
		return err
	}
	if err := c.Get(ctx, types.NamespacedName{Name: expected.Name}, legacy); err != nil {
		if apierrors.IsNotFound(err) {
			// Legacy CR already gone (e.g. mid-upgrade); kind/name/APIVersion match is enough.
			return nil
		}
		return fmt.Errorf("get legacy owner %s/%s: %w", expected.Kind, expected.Name, err)
	}
	if ref.UID != legacy.GetUID() {
		return fmt.Errorf("legacy owner UID %s does not match live %s/%s UID %s",
			ref.UID, expected.Kind, expected.Name, legacy.GetUID())
	}
	return nil
}

func newLegacyOwnerObject(kind string) (client.Object, error) {
	switch kind {
	case legacyBuildServiceKind:
		return &konfluxv1alpha1.KonfluxBuildService{}, nil
	case legacyIntegrationServiceKind:
		return &konfluxv1alpha1.KonfluxIntegrationService{}, nil
	default:
		return nil, fmt.Errorf("unsupported legacy owner kind %q", kind)
	}
}
