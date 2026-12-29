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
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Spoke Namespace / LocalQueue Delete can return while the object is still
// Terminating. Wait before Create so AlreadyExists does not silently succeed
// with the old object (wrong source UID, or same ownership + stale CQ).
//
// Keep the wait short (5s): a stuck Terminating object should fail this
// spoke quickly so the rest of the Job (and Forbid concurrency) is not held
// for tens of seconds. The next CronJob minute retries; lag is at most one
// interval for that tenant on that spoke. Overridable in tests.
var (
	namespaceDeleteWaitTimeout  = 5 * time.Second
	namespaceDeletePollInterval = 200 * time.Millisecond
)

// Config holds sync defaults the operator will eventually bake into the CronJob.
type Config struct {
	// HubID identifies this hub on managed spoke copies. Empty resolves from
	// the hub kube-system Namespace UID at Sync time.
	HubID string
	// TenantSelector selects hub namespaces to sync. Empty uses DefaultTenantSelector.
	TenantSelector string
	// SpokeClusterQueue is forced on spoke LocalQueues. Empty uses DefaultSpokeClusterQueue.
	SpokeClusterQueue string
	// Logger receives conflict / skip messages (log-only surface for now).
	Logger logr.Logger
}

// Spoke is one spoke cluster client the syncer talks to.
type Spoke struct {
	Name   string
	Client client.Client
}

// Syncer copies selected hub tenant namespaces, LocalQueues, and pipeline
// identities (ServiceAccounts, runner Roles, and runner RoleBindings) to
// spokes, and RoleBinds multikueue-sa-workload in each managed spoke tenant
// namespace (#10720).
type Syncer struct {
	Hub    client.Client
	Spokes []Spoke
	Config Config
}

// ErrListHubTenants is wrapped when listing hub tenant namespaces fails.
// Callers (and tests) use errors.Is to detect Sync reached this hub-list step.
var ErrListHubTenants = errors.New("list hub tenants")

// Sync runs one full reconcile pass (create / update / orphan GC).
func (s *Syncer) Sync(ctx context.Context) error {
	if s.Hub == nil {
		return fmt.Errorf("hub client is required")
	}
	cfg := s.normalizedConfig()
	log := cfg.Logger

	hubID := cfg.HubID
	if hubID == "" {
		var err error
		hubID, err = ResolveHubID(ctx, s.Hub)
		if err != nil {
			return err
		}
	}

	log.Info("starting tenant sync",
		"hubID", hubID,
		"tenantSelector", cfg.TenantSelector,
		"spokeClusterQueue", cfg.SpokeClusterQueue,
		"spokes", len(s.Spokes),
	)

	selector, err := labels.Parse(cfg.TenantSelector)
	if err != nil {
		return fmt.Errorf("parse tenant selector %q: %w", cfg.TenantSelector, err)
	}

	var tenants corev1.NamespaceList
	if err := s.Hub.List(ctx, &tenants, &client.ListOptions{LabelSelector: selector}); err != nil {
		return fmt.Errorf("%w: %w", ErrListHubTenants, err)
	}

	expectedNS := map[string]types.UID{}
	expectedLQ := map[string]types.UID{} // key: namespace/name
	expectedSA := map[string]types.UID{}
	expectedRB := map[string]types.UID{}
	expectedSecret := map[string]types.UID{} // key: namespace/name

	// Hub-side listing failures abort the run (shared inputs). Per-spoke work is
	// aggregated so one unhealthy spoke does not block others or GC.
	var spokeErrs []error
	failedNamespaces := make([]map[string]bool, len(s.Spokes))

	for i := range tenants.Items {
		ns := &tenants.Items[i]
		expectedNS[ns.Name] = ns.UID
		log.Info("syncing tenant", "namespace", ns.Name, "uid", ns.UID)

		var hubLQs LocalQueueList
		if err := s.Hub.List(ctx, &hubLQs, client.InNamespace(ns.Name)); err != nil {
			return fmt.Errorf("list LocalQueues in hub namespace %s: %w", ns.Name, err)
		}
		for j := range hubLQs.Items {
			lq := &hubLQs.Items[j]
			expectedLQ[ns.Name+"/"+lq.Name] = lq.UID
		}

		hubSAs, hubRoles, hubRBs, err := s.listHubIdentities(ctx, ns.Name)
		if err != nil {
			return err
		}
		selSAs, selRBs, problems := selectPipelineIdentities(ns.Name, hubSAs, hubRoles, hubRBs)
		for i := range selSAs {
			expectedSA[ns.Name+"/"+selSAs[i].Name] = selSAs[i].UID
		}
		for i := range selRBs {
			expectedRB[ns.Name+"/"+selRBs[i].Name] = selRBs[i].UID
		}

		hubSecrets, err := s.resolveHubRegistrySecrets(ctx, log, ns.Name)
		if err != nil {
			// Per-tenant continue (do not abort later tenants). Soft-collect for
			// GC when possible: missing push Secrets are omitted so spoke copies
			// of deleted hub Secrets can still GC. If keep-set resolve also
			// fails, mark failedNamespaces so Secret GC is deferred — same as
			// spoke sync failures — and still-needed spoke Secrets are not
			// treated as orphans (#10853 review).
			if gcSecrets, gcErr := s.resolveHubRegistrySecretsForGC(ctx, log, ns.Name); gcErr != nil {
				log.Error(gcErr, "registry Secret GC keep-set resolve failed; deferring Secret GC",
					"namespace", ns.Name)
				for i := range s.Spokes {
					if failedNamespaces[i] == nil {
						failedNamespaces[i] = make(map[string]bool)
					}
					failedNamespaces[i][ns.Name] = true
				}
			} else {
				for j := range gcSecrets {
					sec := &gcSecrets[j]
					expectedSecret[ns.Name+"/"+sec.Name] = sec.UID
				}
			}
			log.Error(err, "resolve registry Secrets failed; deferring spoke sync for this namespace",
				"namespace", ns.Name)
			spokeErrs = append(spokeErrs,
				fmt.Errorf("namespace %s: resolve registry Secrets: %w", ns.Name, err))
			continue
		}
		for j := range hubSecrets {
			secret := &hubSecrets[j]
			expectedSecret[ns.Name+"/"+secret.Name] = secret.UID
		}

		for i, spoke := range s.Spokes {
			err := s.syncTenantToSpoke(
				ctx, log, spoke, hubID, cfg.SpokeClusterQueue, selector, ns, hubLQs.Items,
				selSAs, selRBs, problems, hubSecrets)
			if err != nil {
				if failedNamespaces[i] == nil {
					failedNamespaces[i] = make(map[string]bool)
				}
				failedNamespaces[i][ns.Name] = true
				log.Error(err, "spoke tenant sync failed; deferring registry Secret cleanup for this namespace",
					"spoke", spoke.Name, "namespace", ns.Name)
				spokeErrs = append(spokeErrs, fmt.Errorf("spoke %s namespace %s: %w", spoke.Name, ns.Name, err))
			}
		}
	}

	for i, spoke := range s.Spokes {
		if err := s.garbageCollect(
			ctx, log, spoke, hubID, expectedNS, expectedLQ, expectedSA, expectedRB,
			expectedSecret, failedNamespaces[i]); err != nil {
			log.Error(err, "spoke garbage collect failed; continuing other spokes",
				"spoke", spoke.Name)
			spokeErrs = append(spokeErrs, fmt.Errorf("spoke %s garbage collect: %w", spoke.Name, err))
		}
	}

	if err := errors.Join(spokeErrs...); err != nil {
		return err
	}
	log.Info("tenant sync complete")
	return nil
}

// syncTenantToSpoke ensures one hub tenant Namespace, Image Controller registry
// Secrets, pipeline identities, MultiKueue worker RoleBinding, and then its
// LocalQueues on one spoke. Registry credentials and identities reconcile
// before LocalQueues/RoleBinding so a new tenant cannot be dispatched before
// those prerequisites exist. A registry copy failure still reconciles pipeline
// identities (unrelated SA/RoleBinding updates must not wait on Secret sync)
// but withholds MultiKueue RoleBinding and LocalQueues and returns the error.
func (s *Syncer) syncTenantToSpoke(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID, spokeCQ string,
	tenantSelector labels.Selector,
	hubNS *corev1.Namespace,
	hubLQs []LocalQueue,
	hubSAs []corev1.ServiceAccount,
	hubRBs []rbacv1.RoleBinding,
	problems []error,
	hubSecrets []corev1.Secret,
) error {
	claimed, err := s.ensureSpokeNamespace(ctx, log, spoke, hubID, tenantSelector, hubNS)
	if err != nil {
		return err
	}
	// Do not create/update LocalQueues, MultiKueue RoleBindings, pipeline
	// identities, or Secrets in namespaces we do not manage (pre-existing
	// unmanaged, other hub, or source-UID mismatch).
	if !claimed {
		return nil
	}

	var errs []error
	// Prefer installing registry credentials before enabling dispatch, including
	// on retries. Failure does not block identity reconciliation below.
	if err := s.syncRegistrySecretsToSpoke(ctx, log, spoke, hubID, hubNS.Name, hubSecrets); err != nil {
		errs = append(errs, err)
	}
	if len(hubSAs) > 0 || len(hubRBs) > 0 || len(problems) > 0 {
		if err := s.preflightRunnerClusterRoles(ctx, spoke); err != nil {
			return errors.Join(append(errs, err)...)
		}
		if err := s.syncIdentitiesToSpoke(
			ctx, log, spoke, hubID, hubNS.Name, hubSAs, hubRBs, registrySecretNames(hubSecrets),
		); err != nil {
			return errors.Join(append(append(errs, problems...), err)...)
		}
	}
	if len(problems) > 0 {
		return errors.Join(append(errs, problems...)...)
	}
	if len(errs) > 0 {
		// Required registry credentials were not installed; defer dispatch.
		return errors.Join(errs...)
	}
	// Dispatch + Git Secret sync permissions for the MultiKueue worker SA (#10720).
	if err := s.ensureSpokeMultiKueueRoleBinding(ctx, log, spoke, hubID, hubNS); err != nil {
		return err
	}
	for j := range hubLQs {
		if err := s.ensureSpokeLocalQueue(
			ctx, log, spoke, hubID, spokeCQ, hubNS.Name, &hubLQs[j]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Syncer) normalizedConfig() Config {
	cfg := s.Config
	if cfg.TenantSelector == "" {
		cfg.TenantSelector = DefaultTenantSelector
	}
	if cfg.SpokeClusterQueue == "" {
		cfg.SpokeClusterQueue = DefaultSpokeClusterQueue
	}
	if cfg.Logger.GetSink() == nil {
		cfg.Logger = logr.Discard()
	}
	return cfg
}

// ResolveHubID returns the hub kube-system Namespace UID.
func ResolveHubID(ctx context.Context, hub client.Client) (string, error) {
	var ns corev1.Namespace
	if err := hub.Get(ctx, types.NamespacedName{Name: KubeSystemNamespace}, &ns); err != nil {
		return "", fmt.Errorf("resolve hub id from %s: %w", KubeSystemNamespace, err)
	}
	if ns.UID == "" {
		return "", fmt.Errorf("resolve hub id: %s has empty UID", KubeSystemNamespace)
	}
	return string(ns.UID), nil
}

// ensureSpokeNamespace creates or validates the spoke copy of a hub tenant
// namespace. claimed is true when this hub owns the namespace (created now,
// replaced after hub UID change, or already annotated with matching source
// UID); callers must not sync LocalQueues when claimed is false.
func (s *Syncer) ensureSpokeNamespace(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID string,
	tenantSelector labels.Selector,
	hubNS *corev1.Namespace,
) (claimed bool, err error) {
	var existing corev1.Namespace
	err = spoke.Client.Get(ctx, types.NamespacedName{Name: hubNS.Name}, &existing)
	if apierrors.IsNotFound(err) {
		ns := desiredSpokeNamespace(hubID, hubNS, tenantSelector)
		log.Info("creating spoke namespace", "spoke", spoke.Name, "namespace", hubNS.Name)
		if err := spoke.Client.Create(ctx, ns); err != nil {
			// Racing creators: re-get and evaluate ownership instead of failing.
			if !apierrors.IsAlreadyExists(err) {
				return false, fmt.Errorf("create namespace %s on spoke %s: %w", hubNS.Name, spoke.Name, err)
			}
			if err := spoke.Client.Get(ctx, types.NamespacedName{Name: hubNS.Name}, &existing); err != nil {
				return false, fmt.Errorf("get namespace %s on spoke %s after AlreadyExists: %w",
					hubNS.Name, spoke.Name, err)
			}
		} else {
			return true, nil
		}
	} else if err != nil {
		return false, fmt.Errorf("get namespace %s on spoke %s: %w", hubNS.Name, spoke.Name, err)
	}

	// Same name, this hub's markers, but a different source UID: the hub
	// Namespace was deleted and recreated. GC skips expected names, so
	// leave-alone would stuck-drift forever — replace the spoke copy.
	if ownedByThisHub(existing.Annotations, hubID) &&
		existing.Annotations[AnnotationSourceNamespaceUID] != "" &&
		existing.Annotations[AnnotationSourceNamespaceUID] != string(hubNS.UID) {
		return s.replaceSpokeNamespace(ctx, log, spoke, hubID, hubNS, tenantSelector, &existing)
	}

	return evaluateSpokeNamespaceOwnership(log, spoke, hubID, hubNS, &existing)
}

// replaceSpokeNamespace deletes the stale spoke Namespace (UID precondition),
// waits until it is gone (Terminating), then creates one annotated for the new
// hub source UID. Used when the hub Namespace is recreated under the same name.
// Callers sync LocalQueues after a successful claim (claimed=true).
func (s *Syncer) replaceSpokeNamespace(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID string,
	hubNS *corev1.Namespace,
	tenantSelector labels.Selector,
	existing *corev1.Namespace,
) (claimed bool, err error) {
	log.Info("replacing spoke namespace after hub source UID change",
		"spoke", spoke.Name, "namespace", existing.Name,
		"oldSourceUID", existing.Annotations[AnnotationSourceNamespaceUID],
		"newSourceUID", hubNS.UID)
	uid := existing.UID
	if err := spoke.Client.Delete(ctx, existing, &client.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid},
	}); err != nil && !apierrors.IsNotFound(err) {
		return false, fmt.Errorf("delete namespace %s on spoke %s for hub UID replace: %w",
			existing.Name, spoke.Name, err)
	}
	if err := waitSpokeNamespaceGone(ctx, spoke, existing.Name); err != nil {
		return false, fmt.Errorf("wait for namespace %s deletion on spoke %s after hub UID replace: %w",
			existing.Name, spoke.Name, err)
	}
	ns := desiredSpokeNamespace(hubID, hubNS, tenantSelector)
	if err := spoke.Client.Create(ctx, ns); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return false, fmt.Errorf("create namespace %s on spoke %s after hub UID replace: %w",
				hubNS.Name, spoke.Name, err)
		}
		var current corev1.Namespace
		if err := spoke.Client.Get(ctx, types.NamespacedName{Name: hubNS.Name}, &current); err != nil {
			return false, fmt.Errorf("get namespace %s on spoke %s after replace AlreadyExists: %w",
				hubNS.Name, spoke.Name, err)
		}
		claimed, err := evaluateSpokeNamespaceOwnership(log, spoke, hubID, hubNS, &current)
		if err != nil {
			return false, err
		}
		if !claimed {
			// Still Terminating / wrong markers after wait — do not exit 0
			// with LocalQueues unsynced (Gal #3 / #5).
			return false, fmt.Errorf(
				"namespace %s on spoke %s still present after hub UID replace without matching ownership",
				hubNS.Name, spoke.Name)
		}
		return true, nil
	}
	return true, nil
}

// waitSpokeNamespaceGone polls until Get returns NotFound (Namespace finished
// Terminating). Returns a timeout error if the object remains.
func waitSpokeNamespaceGone(ctx context.Context, spoke Spoke, name string) error {
	return wait.PollUntilContextTimeout(ctx, namespaceDeletePollInterval, namespaceDeleteWaitTimeout, true,
		func(ctx context.Context) (bool, error) {
			var ns corev1.Namespace
			err := spoke.Client.Get(ctx, types.NamespacedName{Name: name}, &ns)
			if apierrors.IsNotFound(err) {
				return true, nil
			}
			if err != nil {
				return false, err
			}
			return false, nil
		})
}

func (s *Syncer) ensureSpokeLocalQueue(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID, spokeCQ, namespace string,
	hubLQ *LocalQueue,
) error {
	desired := desiredSpokeLocalQueue(hubID, spokeCQ, namespace, hubLQ)

	var existing LocalQueue
	err := spoke.Client.Get(ctx, types.NamespacedName{Name: hubLQ.Name, Namespace: namespace}, &existing)
	if apierrors.IsNotFound(err) {
		log.Info("creating spoke LocalQueue",
			"spoke", spoke.Name, "namespace", namespace, "localQueue", hubLQ.Name)
		if err := spoke.Client.Create(ctx, desired); err != nil {
			// Racing creators: re-get and continue with ownership / patch path.
			if !apierrors.IsAlreadyExists(err) {
				return fmt.Errorf("create LocalQueue %s/%s on spoke %s: %w",
					namespace, hubLQ.Name, spoke.Name, err)
			}
			if err := spoke.Client.Get(ctx, types.NamespacedName{
				Name: hubLQ.Name, Namespace: namespace,
			}, &existing); err != nil {
				return fmt.Errorf("get LocalQueue %s/%s on spoke %s after AlreadyExists: %w",
					namespace, hubLQ.Name, spoke.Name, err)
			}
		} else {
			return nil
		}
	} else if err != nil {
		return fmt.Errorf("get LocalQueue %s/%s on spoke %s: %w", namespace, hubLQ.Name, spoke.Name, err)
	}

	// Require the full ownership marker set + exact hub LQ UID before mutate.
	// Annotations alone are not authz; missing/forged markers → leave alone.
	if !localQueueOwnedForUpdate(existing.Annotations, hubID, hubLQ.UID) {
		if existing.Annotations[AnnotationSourceHub] == "" ||
			existing.Annotations[AnnotationManagedBy] == "" {
			log.Info("conflict: pre-existing unmanaged LocalQueue; leaving alone",
				"spoke", spoke.Name, "namespace", namespace, "localQueue", existing.Name)
			return nil
		}
		// Same name, this hub's markers, but a different source UID: the hub
		// LocalQueue was deleted and recreated. GC skips expected names, so
		// leave-alone would stuck-drift forever — replace the spoke copy.
		if ownedByThisHub(existing.Annotations, hubID) &&
			existing.Annotations[AnnotationSourceLocalQueueUID] != "" &&
			existing.Annotations[AnnotationSourceLocalQueueUID] != string(hubLQ.UID) {
			return s.replaceSpokeLocalQueue(ctx, log, spoke, namespace, &existing, desired)
		}
		log.Info("keeping LocalQueue; ownership markers incomplete or mismatched",
			"spoke", spoke.Name, "namespace", namespace, "localQueue", existing.Name,
			"ownerHub", existing.Annotations[AnnotationSourceHub],
			"managedBy", existing.Annotations[AnnotationManagedBy],
			"sourceUID", existing.Annotations[AnnotationSourceLocalQueueUID],
			"wantUID", hubLQ.UID)
		return nil
	}

	// clusterQueue is immutable in Kueue v1beta2 — cannot patch it. Spoke
	// tenant content is ephemeral / CronJob-owned: replace when CQ drifts.
	if existing.Spec.ClusterQueue != spokeCQ {
		log.Info("replacing spoke LocalQueue; clusterQueue is immutable and differs",
			"spoke", spoke.Name, "namespace", namespace, "localQueue", existing.Name,
			"have", existing.Spec.ClusterQueue, "want", spokeCQ)
		return s.replaceSpokeLocalQueue(ctx, log, spoke, namespace, &existing, desired)
	}

	// Patch only owned mutable fields so a full Update cannot clear Spec
	// fields this minimal type does not model (e.g. fairSharing). See
	// LocalQueue docs. OptimisticLock (resourceVersion) guards against a
	// delete+recreate race replacing a managed LQ with an unmanaged
	// same-name object between Get and Patch — conflict fails this spoke
	// and retries next CronJob.
	original := existing.DeepCopy()
	patch := existing.DeepCopy()
	if patch.Annotations == nil {
		patch.Annotations = map[string]string{}
	}
	patch.Annotations[AnnotationManagedBy] = ManagedByValue
	patch.Annotations[AnnotationSourceHub] = hubID
	patch.Annotations[AnnotationSourceLocalQueueUID] = string(hubLQ.UID)
	patch.Spec.StopPolicy = hubLQ.Spec.StopPolicy

	log.Info("reconciling spoke LocalQueue",
		"spoke", spoke.Name, "namespace", namespace, "localQueue", hubLQ.Name)
	if err := spoke.Client.Patch(ctx, patch,
		client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})); err != nil {
		return fmt.Errorf("patch LocalQueue %s/%s on spoke %s: %w", namespace, hubLQ.Name, spoke.Name, err)
	}
	return nil
}

func desiredSpokeLocalQueue(hubID, spokeCQ, namespace string, hubLQ *LocalQueue) *LocalQueue {
	return &LocalQueue{
		TypeMeta: metav1.TypeMeta{
			APIVersion: GroupVersion.String(),
			Kind:       "LocalQueue",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      hubLQ.Name,
			Namespace: namespace,
			Annotations: map[string]string{
				AnnotationManagedBy:           ManagedByValue,
				AnnotationSourceHub:           hubID,
				AnnotationSourceLocalQueueUID: string(hubLQ.UID),
			},
		},
		Spec: LocalQueueSpec{
			ClusterQueue: spokeCQ,
			StopPolicy:   hubLQ.Spec.StopPolicy,
		},
	}
}

// replaceSpokeLocalQueue deletes the spoke LocalQueue (UID precondition),
// waits until it is gone (Terminating), then creates the desired object.
// Used when the hub LocalQueue is recreated under the same name (source UID
// change) or when clusterQueue must change (immutable in Kueue).
//
// Preflight: a single Get of desired.Spec.ClusterQueue on the spoke. If it is
// missing, refuse to Delete so a typo’d spokeClusterQueue does not wipe
// working queues. No wait/poll — CQ provisioning is outside this CronJob;
// the next run retries once the CQ exists.
func (s *Syncer) replaceSpokeLocalQueue(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	namespace string,
	existing *LocalQueue,
	desired *LocalQueue,
) error {
	if err := ensureSpokeClusterQueueExists(ctx, spoke, desired.Spec.ClusterQueue); err != nil {
		return err
	}
	log.Info("replacing spoke LocalQueue",
		"spoke", spoke.Name, "namespace", namespace, "localQueue", existing.Name,
		"oldSourceUID", existing.Annotations[AnnotationSourceLocalQueueUID],
		"newSourceUID", desired.Annotations[AnnotationSourceLocalQueueUID],
		"oldClusterQueue", existing.Spec.ClusterQueue,
		"newClusterQueue", desired.Spec.ClusterQueue)
	uid := existing.UID
	if err := spoke.Client.Delete(ctx, existing, &client.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid},
	}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete LocalQueue %s/%s on spoke %s for replace: %w",
			namespace, existing.Name, spoke.Name, err)
	}
	if err := waitSpokeLocalQueueGone(ctx, spoke, namespace, existing.Name); err != nil {
		return fmt.Errorf("wait for LocalQueue %s/%s deletion on spoke %s after replace: %w",
			namespace, existing.Name, spoke.Name, err)
	}
	if err := spoke.Client.Create(ctx, desired); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create LocalQueue %s/%s on spoke %s after replace: %w",
				namespace, desired.Name, spoke.Name, err)
		}
		// Race / still present: only treat as success if the live object is
		// already the desired reclaim (not Terminating, owned, matching CQ).
		var current LocalQueue
		if err := spoke.Client.Get(ctx, types.NamespacedName{
			Name: desired.Name, Namespace: namespace,
		}, &current); err != nil {
			return fmt.Errorf("get LocalQueue %s/%s on spoke %s after replace AlreadyExists: %w",
				namespace, desired.Name, spoke.Name, err)
		}
		if current.DeletionTimestamp != nil {
			return fmt.Errorf("LocalQueue %s/%s on spoke %s still terminating after replace",
				namespace, desired.Name, spoke.Name)
		}
		if !localQueueOwnedForUpdate(current.Annotations, desired.Annotations[AnnotationSourceHub],
			types.UID(desired.Annotations[AnnotationSourceLocalQueueUID])) {
			return fmt.Errorf("LocalQueue %s/%s on spoke %s exists after replace but ownership mismatch",
				namespace, desired.Name, spoke.Name)
		}
		if current.Spec.ClusterQueue != desired.Spec.ClusterQueue {
			return fmt.Errorf("LocalQueue %s/%s on spoke %s exists after replace but clusterQueue %q != desired %q",
				namespace, desired.Name, spoke.Name, current.Spec.ClusterQueue, desired.Spec.ClusterQueue)
		}
	}
	return nil
}

// ensureSpokeClusterQueueExists does one Get of the named ClusterQueue on the
// spoke. NotFound (or Get error) refuses LocalQueue replace so the existing
// managed queue is left alone until config/bootstrap is fixed.
func ensureSpokeClusterQueueExists(ctx context.Context, spoke Spoke, name string) error {
	var cq ClusterQueue
	err := spoke.Client.Get(ctx, types.NamespacedName{Name: name}, &cq)
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("ClusterQueue %q not found on spoke %s; refusing LocalQueue replace",
			name, spoke.Name)
	}
	if err != nil {
		return fmt.Errorf("get ClusterQueue %q on spoke %s: %w", name, spoke.Name, err)
	}
	return nil
}

// waitSpokeLocalQueueGone polls until Get returns NotFound (LocalQueue
// finished Terminating). Same short timeout philosophy as waitSpokeNamespaceGone.
func waitSpokeLocalQueueGone(ctx context.Context, spoke Spoke, namespace, name string) error {
	return wait.PollUntilContextTimeout(ctx, namespaceDeletePollInterval, namespaceDeleteWaitTimeout, true,
		func(ctx context.Context) (bool, error) {
			var lq LocalQueue
			err := spoke.Client.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, &lq)
			if apierrors.IsNotFound(err) {
				return true, nil
			}
			if err != nil {
				return false, err
			}
			return false, nil
		})
}

// desiredSpokeNamespace is the spoke Namespace for a hub tenant: ownership
// annotations plus selector keys copied from the hub, e.g. konflux-ci.dev/type).
func desiredSpokeNamespace(hubID string, hubNS *corev1.Namespace, tenantSelector labels.Selector) *corev1.Namespace {
	return &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: hubNS.Name,
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          hubID,
				AnnotationSourceNamespaceUID: string(hubNS.UID),
			},
			Labels: copyTenantSelectorLabels(hubNS.Labels, tenantSelector),
		},
	}
}

// copyTenantSelectorLabels copies hub label values for keys referenced by
// TenantSelector. Example: selector konflux-ci.dev/type=tenant → copy only
// that key's value from the hub Namespace. Other hub labels are dropped.
func copyTenantSelectorLabels(hub map[string]string, sel labels.Selector) map[string]string {
	if len(hub) == 0 || sel == nil {
		return nil
	}
	reqs, ok := sel.Requirements()
	if !ok {
		return nil
	}
	var out map[string]string
	for i := range reqs {
		key := reqs[i].Key()
		if v, has := hub[key]; has {
			if out == nil {
				out = make(map[string]string)
			}
			out[key] = v
		}
	}
	return out
}

func evaluateSpokeNamespaceOwnership(
	log logr.Logger,
	spoke Spoke,
	hubID string,
	hubNS *corev1.Namespace,
	existing *corev1.Namespace,
) (claimed bool, err error) {
	if !ownedByThisHub(existing.Annotations, hubID) {
		if existing.Annotations[AnnotationSourceHub] == "" ||
			existing.Annotations[AnnotationManagedBy] == "" {
			log.Info("keeping unmanaged spoke namespace", "spoke", spoke.Name, "namespace", existing.Name)
			return false, nil
		}
		log.Info("keeping spoke namespace owned by other hub",
			"spoke", spoke.Name, "namespace", existing.Name,
			"ownerHub", existing.Annotations[AnnotationSourceHub],
			"managedBy", existing.Annotations[AnnotationManagedBy])
		return false, nil
	}
	if existing.Annotations[AnnotationSourceNamespaceUID] != string(hubNS.UID) {
		// Nonempty mismatched UID is handled by replaceSpokeNamespace before
		// this helper runs. Empty/incomplete source UID → leave alone.
		log.Info("skipping spoke namespace with UID mismatch",
			"spoke", spoke.Name, "namespace", existing.Name,
			"want", hubNS.UID, "have", existing.Annotations[AnnotationSourceNamespaceUID])
		return false, nil
	}
	return true, nil
}

// ownedByThisHub is true when managed-by and source-hub both match this syncer.
// See package comment on annotation constants: markers are not spoke authz.
func ownedByThisHub(ann map[string]string, hubID string) bool {
	return ann[AnnotationManagedBy] == ManagedByValue && ann[AnnotationSourceHub] == hubID
}

// localQueueOwnedForUpdate requires full markers plus an exact hub LocalQueue UID.
func localQueueOwnedForUpdate(ann map[string]string, hubID string, hubUID types.UID) bool {
	return ownedByThisHub(ann, hubID) && ann[AnnotationSourceLocalQueueUID] == string(hubUID)
}

// localQueueOwnedForGC requires full markers before orphan delete. The hub
// LocalQueue is already NotFound, so exact UID equality cannot be checked —
// only that a source UID was recorded. Forged annotations can still pass;
// rely on spoke RBAC (see annotation constants).
func localQueueOwnedForGC(ann map[string]string, hubID string) bool {
	return ownedByThisHub(ann, hubID) && ann[AnnotationSourceLocalQueueUID] != ""
}

// namespaceOwnedForGC mirrors localQueueOwnedForGC for spoke Namespaces.
func namespaceOwnedForGC(ann map[string]string, hubID string) bool {
	return ownedByThisHub(ann, hubID) && ann[AnnotationSourceNamespaceUID] != ""
}

// garbageCollect deletes spoke Namespaces/LocalQueues/MultiKueue RoleBindings/
// registry Secrets/pipeline identities that carry this hub's ownership markers
// when the corresponding hub object is gone. Child GC runs only inside
// Namespaces that still look hub-owned: clearing NS markers to preserve a
// Namespace also leaves managed children alone. Marker checks reduce accidents;
// they are not a substitute for locking down annotation edit rights on the spoke
// (see annotation constants).
func (s *Syncer) garbageCollect(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID string,
	expectedNS map[string]types.UID,
	expectedLQ map[string]types.UID,
	expectedSA map[string]types.UID,
	expectedRB map[string]types.UID,
	expectedSecret map[string]types.UID,
	failedNamespaces map[string]bool,
) error {
	var allNS corev1.NamespaceList
	if err := spoke.Client.List(ctx, &allNS); err != nil {
		return fmt.Errorf("list namespaces on spoke %s: %w", spoke.Name, err)
	}

	var gcErr error
	for i := range allNS.Items {
		ns := &allNS.Items[i]
		if !ownedByThisHub(ns.Annotations, hubID) {
			continue
		}
		if wantUID, ok := expectedNS[ns.Name]; ok {
			// Name is selected on the hub, but a recreate can leave the spoke
			// Namespace pointing at a previous hub UID. Mutate already skips
			// that NS; do not GC its LocalQueues/Secrets either (would strip
			// objects from a Namespace we refuse to manage).
			if ns.Annotations[AnnotationSourceNamespaceUID] != string(wantUID) {
				log.Info("skipping LocalQueue/Secret GC in spoke namespace with UID mismatch",
					"spoke", spoke.Name, "namespace", ns.Name,
					"want", wantUID, "have", ns.Annotations[AnnotationSourceNamespaceUID])
				continue
			}
			// Still a selected tenant for this hub UID: GC orphan children inside.
			// The MultiKueue RoleBinding is reconciled on the ensure path; the
			// hub Namespace still exists so its orphan GC is a no-op here.
			if err := s.gcLocalQueuesInNamespace(ctx, log, spoke, hubID, ns.Name, expectedLQ); err != nil {
				return errors.Join(gcErr, err)
			}
			if err := s.gcIdentitiesInNamespace(
				ctx, log, spoke, hubID, ns.Name, expectedSA, expectedRB, true); err != nil {
				return errors.Join(gcErr, err)
			}
			// A renamed credential may still be needed if its replacement failed to sync.
			if failedNamespaces[ns.Name] {
				continue
			}
			if err := s.gcRegistrySecretsInNamespace(ctx, log, spoke, hubID, ns.Name, expectedSecret); err != nil {
				return errors.Join(gcErr, err)
			}
			continue
		}

		// Not in current tenant selection. Still GC managed children via
		// direct hub Get (no selector): removing the tenant label must not
		// leave spoke objects orphaned after the hub object is deleted. The
		// MultiKueue RoleBinding follows the same hub-Namespace presence rule.
		// For registry Secrets, rebuild a keep set by resolving hub
		// ImageRepository references in this namespace so removing the tenant
		// label does not strip credentials while their hub sources remain
		// (unlike expectedSecret, which only covers currently selected
		// tenants). Then delete the spoke NS only if the hub NS is gone.
		if err := s.gcLocalQueuesInNamespace(ctx, log, spoke, hubID, ns.Name, expectedLQ); err != nil {
			return errors.Join(gcErr, err)
		}
		if err := s.gcIdentitiesInNamespace(
			ctx, log, spoke, hubID, ns.Name, expectedSA, expectedRB, false); err != nil {
			return errors.Join(gcErr, err)
		}
		if err := s.gcMultiKueueRoleBindingsInNamespace(ctx, log, spoke, hubID, ns.Name); err != nil {
			return errors.Join(gcErr, err)
		}
		secretKeep := map[string]types.UID{}
		hubSecrets, err := s.resolveHubRegistrySecretsForGC(ctx, log, ns.Name)
		if err != nil {
			log.Error(err, "skipping registry Secret GC in deselected namespace",
				"spoke", spoke.Name, "namespace", ns.Name)
			gcErr = errors.Join(gcErr, fmt.Errorf(
				"resolve registry Secrets in deselected namespace %s: %w", ns.Name, err))
		} else {
			for i := range hubSecrets {
				sec := &hubSecrets[i]
				secretKeep[ns.Name+"/"+sec.Name] = sec.UID
			}
			if err := s.gcRegistrySecretsInNamespace(
				ctx, log, spoke, hubID, ns.Name, secretKeep); err != nil {
				return errors.Join(gcErr, err)
			}
		}
		if err := s.deleteSpokeNamespaceIfOrphan(ctx, log, spoke, hubID, ns); err != nil {
			return errors.Join(gcErr, err)
		}
	}
	return gcErr
}

func (s *Syncer) gcLocalQueuesInNamespace(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID, namespace string,
	expectedLQ map[string]types.UID,
) error {
	var list LocalQueueList
	if err := spoke.Client.List(ctx, &list, client.InNamespace(namespace)); err != nil {
		return fmt.Errorf("list LocalQueues in %s on spoke %s: %w", namespace, spoke.Name, err)
	}
	for i := range list.Items {
		lq := &list.Items[i]
		if !ownedByThisHub(lq.Annotations, hubID) {
			continue
		}
		key := namespace + "/" + lq.Name
		if _, ok := expectedLQ[key]; ok {
			continue
		}
		if err := s.deleteSpokeLocalQueueIfOrphan(ctx, log, spoke, hubID, namespace, lq); err != nil {
			return err
		}
	}
	return nil
}

func (s *Syncer) deleteSpokeNamespaceIfOrphan(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID string,
	spokeNS *corev1.Namespace,
) error {
	var hubNS corev1.Namespace
	err := s.Hub.Get(ctx, types.NamespacedName{Name: spokeNS.Name}, &hubNS)
	if err == nil {
		// Hub still has the namespace (even if unlabeled) — keep spoke copy.
		return nil
	}
	if !apierrors.IsNotFound(err) {
		log.Info("skipping spoke namespace delete; hub lookup failed",
			"spoke", spoke.Name, "namespace", spokeNS.Name, "error", err.Error())
		return nil
	}

	if !namespaceOwnedForGC(spokeNS.Annotations, hubID) {
		log.Info("skipping spoke namespace delete; ownership markers incomplete or mismatched",
			"spoke", spoke.Name, "namespace", spokeNS.Name,
			"ownerHub", spokeNS.Annotations[AnnotationSourceHub],
			"managedBy", spokeNS.Annotations[AnnotationManagedBy],
			"sourceUID", spokeNS.Annotations[AnnotationSourceNamespaceUID])
		return nil
	}

	log.Info("deleting orphan spoke namespace", "spoke", spoke.Name, "namespace", spokeNS.Name)
	uid := spokeNS.UID
	if err := spoke.Client.Delete(ctx, spokeNS, &client.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid},
	}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete namespace %s on spoke %s: %w", spokeNS.Name, spoke.Name, err)
	}
	return nil
}

func (s *Syncer) deleteSpokeLocalQueueIfOrphan(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID, namespace string,
	spokeLQ *LocalQueue,
) error {
	var hubLQ LocalQueue
	err := s.Hub.Get(ctx, types.NamespacedName{Name: spokeLQ.Name, Namespace: namespace}, &hubLQ)
	if err == nil {
		return nil
	}
	if !apierrors.IsNotFound(err) {
		log.Info("skipping spoke LocalQueue delete; hub lookup failed",
			"spoke", spoke.Name, "namespace", namespace, "localQueue", spokeLQ.Name, "error", err.Error())
		return nil
	}

	if !localQueueOwnedForGC(spokeLQ.Annotations, hubID) {
		log.Info("skipping spoke LocalQueue delete; ownership markers incomplete or mismatched",
			"spoke", spoke.Name, "namespace", namespace, "localQueue", spokeLQ.Name,
			"ownerHub", spokeLQ.Annotations[AnnotationSourceHub],
			"managedBy", spokeLQ.Annotations[AnnotationManagedBy],
			"sourceUID", spokeLQ.Annotations[AnnotationSourceLocalQueueUID])
		return nil
	}

	log.Info("deleting orphan spoke LocalQueue",
		"spoke", spoke.Name, "namespace", namespace, "localQueue", spokeLQ.Name)
	uid := spokeLQ.UID
	if err := spoke.Client.Delete(ctx, spokeLQ, &client.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid},
	}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete LocalQueue %s/%s on spoke %s: %w", namespace, spokeLQ.Name, spoke.Name, err)
	}
	return nil
}
