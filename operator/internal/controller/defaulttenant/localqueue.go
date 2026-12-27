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

package defaulttenant

import (
	"context"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/condition"
	"github.com/konflux-ci/konflux-ci/operator/internal/constant"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tenantsync"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tracking"
)

const (
	// DefaultLocalQueueName matches tekton-kueue's default queueName.
	DefaultLocalQueueName = "pipelines-queue"
	// DefaultLocalQueueClusterQueue matches Kind / MultiKueue hub ClusterQueue.
	DefaultLocalQueueClusterQueue = tenantsync.DefaultSpokeClusterQueue
	// localQueueAPIRetryInterval is used when LocalQueue is opted in but the
	// Kueue CRD is not yet installed (same idea as trust-manager Bundle retry).
	localQueueAPIRetryInterval = 30 * time.Second
	// localQueueReplaceWaitTimeout bounds waiting for a Terminating LocalQueue
	// after delete+recreate for an immutable ClusterQueue change.
	localQueueReplaceWaitTimeout  = 5 * time.Second
	localQueueReplacePollInterval = 200 * time.Millisecond
)

var localQueueGVK = schema.GroupVersionKind{
	Group:   tenantsync.GroupVersion.Group,
	Version: tenantsync.GroupVersion.Version,
	Kind:    "LocalQueue",
}

// syncLocalQueue creates/reconciles the opted-in LocalQueue in default-tenant.
// When enabled it returns a LocalQueueProvisioned condition for status surfacing;
// when disabled/omitted it returns an empty condition so stale cleanup can drop
// the type (CleanupOrphans removes a previously owned LocalQueue if listed).
// When the Kueue LocalQueue API is not installed, requeue so a late CRD install
// converges without requiring an unrelated child-CR event.
//
// Pre-existing LocalQueues not controlled by this KonfluxDefaultTenant are left
// alone (no ApplyOwned / no adoption) so opt-out cannot delete an
// administrator-managed queue. Kueue marks LocalQueue.spec.clusterQueue
// immutable; if an owned queue's ClusterQueue drifts, delete+recreate (same
// strategy as tenantsync) instead of failing ApplyOwned forever.
func (r *KonfluxDefaultTenantReconciler) syncLocalQueue(
	ctx context.Context,
	tc *tracking.Client,
	dt *konfluxv1alpha1.KonfluxDefaultTenant,
) (result ctrl.Result, cond metav1.Condition, err error) {
	log := logf.FromContext(ctx)
	defer func() {
		if err != nil || !shouldPreserveOwnedLocalQueues(cond) {
			return
		}
		if preserveErr := r.preserveOwnedLocalQueues(ctx, tc, dt); preserveErr != nil {
			result = ctrl.Result{}
			cond = metav1.Condition{}
			err = preserveErr
		}
	}()

	lqSpec := dt.Spec.LocalQueue
	if !lqSpec.IsEnabled() {
		// No condition when off: WithExtraConditions is skipped so
		// CleanupStaleConditions can drop LocalQueueProvisioned after opt-out,
		// and default installs do not publish a noisy False on every Konflux.
		return ctrl.Result{}, metav1.Condition{}, nil
	}

	name := lqSpec.Name
	if name == "" {
		name = DefaultLocalQueueName
	}
	cq := lqSpec.ClusterQueue
	if cq == "" {
		cq = DefaultLocalQueueClusterQueue
	}

	desired := desiredLocalQueue(name, cq)

	existing := &tenantsync.LocalQueue{}
	err = r.Get(ctx, client.ObjectKey{Name: name, Namespace: DefaultTenantNamespace}, existing)
	switch {
	case apierrors.IsNotFound(err):
		if err := ensureClusterQueueExists(ctx, r.clusterQueueReader(), cq); err != nil {
			if meta.IsNoMatchError(err) {
				return r.localQueueAPIMissingResult(ctx, name)
			}
			if apierrors.IsNotFound(err) {
				return r.localQueueClusterQueueMissingResult(ctx, name, cq)
			}
			return ctrl.Result{}, metav1.Condition{}, err
		}
		return r.createLocalQueue(ctx, tc, dt, desired)
	case err != nil:
		if meta.IsNoMatchError(err) {
			return r.localQueueAPIMissingResult(ctx, name)
		}
		return ctrl.Result{}, metav1.Condition{}, fmt.Errorf("get LocalQueue %s/%s: %w", DefaultTenantNamespace, name, err)
	case !metav1.IsControlledBy(existing, dt):
		log.Info("conflict: pre-existing unmanaged LocalQueue; leaving alone",
			"namespace", DefaultTenantNamespace, "localQueue", name)
		return ctrl.Result{}, localQueueConflictCondition(name), nil
	case existing.Spec.ClusterQueue != cq:
		log.Info("replacing owned LocalQueue; clusterQueue is immutable and differs",
			"namespace", DefaultTenantNamespace, "localQueue", name,
			"have", existing.Spec.ClusterQueue, "want", cq)
		result, replaceCond, err := r.replaceOwnedLocalQueue(ctx, tc, dt, existing, desired)
		if err != nil {
			if meta.IsNoMatchError(err) {
				return r.localQueueAPIMissingResult(ctx, name)
			}
			if apierrors.IsNotFound(err) {
				return r.localQueueClusterQueueMissingResult(ctx, name, cq)
			}
			return ctrl.Result{}, metav1.Condition{}, err
		}
		return result, replaceCond, nil
	default:
		return r.applyLocalQueue(ctx, tc, desired)
	}
}

func (r *KonfluxDefaultTenantReconciler) applyLocalQueue(
	ctx context.Context,
	tc *tracking.Client,
	lq *tenantsync.LocalQueue,
) (ctrl.Result, metav1.Condition, error) {
	log := logf.FromContext(ctx)
	if err := tc.ApplyOwned(ctx, lq); err != nil {
		if meta.IsNoMatchError(err) {
			return r.localQueueAPIMissingResult(ctx, lq.Name)
		}
		return ctrl.Result{}, metav1.Condition{}, fmt.Errorf("apply LocalQueue %s/%s: %w", DefaultTenantNamespace, lq.Name, err)
	}
	log.Info("Applied LocalQueue in default-tenant",
		"name", lq.Name, "clusterQueue", lq.Spec.ClusterQueue)
	return ctrl.Result{}, localQueueProvisionedCondition(lq.Name, lq.Spec.ClusterQueue), nil
}

func (r *KonfluxDefaultTenantReconciler) createLocalQueue(
	ctx context.Context,
	tc *tracking.Client,
	dt *konfluxv1alpha1.KonfluxDefaultTenant,
	desired *tenantsync.LocalQueue,
) (ctrl.Result, metav1.Condition, error) {
	log := logf.FromContext(ctx)
	if err := tc.CreateOwned(ctx, desired); err != nil {
		if meta.IsNoMatchError(err) {
			return r.localQueueAPIMissingResult(ctx, desired.Name)
		}
		if !apierrors.IsAlreadyExists(err) {
			return ctrl.Result{}, metav1.Condition{}, fmt.Errorf(
				"create LocalQueue %s/%s: %w", DefaultTenantNamespace, desired.Name, err)
		}

		live := &tenantsync.LocalQueue{}
		err = r.localQueueReader().Get(ctx, client.ObjectKey{
			Name:      desired.Name,
			Namespace: DefaultTenantNamespace,
		}, live)
		if err != nil {
			if meta.IsNoMatchError(err) {
				return r.localQueueAPIMissingResult(ctx, desired.Name)
			}
			return ctrl.Result{}, metav1.Condition{}, fmt.Errorf(
				"get live LocalQueue %s/%s after create conflict: %w", DefaultTenantNamespace, desired.Name, err)
		}
		if !metav1.IsControlledBy(live, dt) {
			log.Info("conflict: concurrently created unmanaged LocalQueue; leaving alone",
				"namespace", DefaultTenantNamespace, "localQueue", desired.Name)
			return ctrl.Result{}, localQueueConflictCondition(desired.Name), nil
		}
		return r.applyLocalQueue(ctx, tc, desired)
	}

	log.Info("Created LocalQueue in default-tenant",
		"name", desired.Name, "clusterQueue", desired.Spec.ClusterQueue)
	return ctrl.Result{}, localQueueProvisionedCondition(desired.Name, desired.Spec.ClusterQueue), nil
}

func shouldPreserveOwnedLocalQueues(cond metav1.Condition) bool {
	return cond.Status == metav1.ConditionFalse &&
		(cond.Reason == condition.ReasonLocalQueueAPIMissing ||
			cond.Reason == condition.ReasonLocalQueueClusterQueueMissing ||
			cond.Reason == condition.ReasonLocalQueueConflict)
}

func (r *KonfluxDefaultTenantReconciler) preserveOwnedLocalQueues(
	ctx context.Context,
	tc *tracking.Client,
	dt *konfluxv1alpha1.KonfluxDefaultTenant,
) error {
	var queues tenantsync.LocalQueueList
	err := tc.List(ctx, &queues,
		client.InNamespace(DefaultTenantNamespace),
		client.MatchingLabels{constant.KonfluxOwnerLabel: dt.Name},
	)
	if err != nil {
		if meta.IsNoMatchError(err) {
			return nil
		}
		return fmt.Errorf("list owned LocalQueues in %s: %w", DefaultTenantNamespace, err)
	}

	for i := range queues.Items {
		queue := &queues.Items[i]
		if metav1.IsControlledBy(queue, dt) {
			tc.Track(queue)
		}
	}
	return nil
}

func (r *KonfluxDefaultTenantReconciler) localQueueAPIMissingResult(ctx context.Context, name string) (ctrl.Result, metav1.Condition, error) {
	logf.FromContext(ctx).Info("Kueue LocalQueue API not available; will retry LocalQueue provision",
		"namespace", DefaultTenantNamespace, "localQueue", name,
		"requeueAfter", localQueueAPIRetryInterval)
	return ctrl.Result{RequeueAfter: localQueueAPIRetryInterval}, localQueueAPIMissingCondition(name), nil
}

func (r *KonfluxDefaultTenantReconciler) localQueueClusterQueueMissingResult(
	ctx context.Context, name, clusterQueue string,
) (ctrl.Result, metav1.Condition, error) {
	logf.FromContext(ctx).Info("ClusterQueue not found; will retry LocalQueue provision",
		"namespace", DefaultTenantNamespace, "localQueue", name,
		"clusterQueue", clusterQueue, "requeueAfter", localQueueAPIRetryInterval)
	return ctrl.Result{RequeueAfter: localQueueAPIRetryInterval},
		localQueueClusterQueueMissingCondition(name, clusterQueue), nil
}

func localQueueProvisionedCondition(name, clusterQueue string) metav1.Condition {
	return metav1.Condition{
		Type:    constant.ConditionTypeLocalQueueProvisioned,
		Status:  metav1.ConditionTrue,
		Reason:  condition.ReasonLocalQueueProvisioned,
		Message: fmt.Sprintf("LocalQueue %s/%s applied (clusterQueue=%s)", DefaultTenantNamespace, name, clusterQueue),
	}
}

func localQueueAPIMissingCondition(name string) metav1.Condition {
	return metav1.Condition{
		Type:   constant.ConditionTypeLocalQueueProvisioned,
		Status: metav1.ConditionFalse,
		Reason: condition.ReasonLocalQueueAPIMissing,
		Message: fmt.Sprintf(
			"LocalQueue %s/%s requested but kueue.x-k8s.io LocalQueue API is not installed; will retry",
			DefaultTenantNamespace, name),
	}
}

func localQueueClusterQueueMissingCondition(name, clusterQueue string) metav1.Condition {
	return metav1.Condition{
		Type:   constant.ConditionTypeLocalQueueProvisioned,
		Status: metav1.ConditionFalse,
		Reason: condition.ReasonLocalQueueClusterQueueMissing,
		Message: fmt.Sprintf(
			"LocalQueue %s/%s requested but ClusterQueue %q is not installed; will retry",
			DefaultTenantNamespace, name, clusterQueue),
	}
}

func localQueueConflictCondition(name string) metav1.Condition {
	return metav1.Condition{
		Type:   constant.ConditionTypeLocalQueueProvisioned,
		Status: metav1.ConditionFalse,
		Reason: condition.ReasonLocalQueueConflict,
		Message: fmt.Sprintf(
			"LocalQueue %s/%s exists and is not controlled by KonfluxDefaultTenant; leaving alone (no adoption)",
			DefaultTenantNamespace, name),
	}
}

func localQueueReplacingCondition(name string, uid types.UID) metav1.Condition {
	return metav1.Condition{
		Type:   constant.ConditionTypeLocalQueueProvisioned,
		Status: metav1.ConditionFalse,
		Reason: condition.ReasonLocalQueueReplacing,
		Message: fmt.Sprintf(
			"LocalQueue %s/%s (uid=%s) is still terminating after ClusterQueue replace; will retry",
			DefaultTenantNamespace, name, uid),
	}
}

// replaceOwnedLocalQueue deletes an owned LocalQueue (UID precondition), waits
// until it is gone, then recreates it with the desired ClusterQueue. Refuses
// to delete when the target ClusterQueue is missing (same guard as tenantsync).
func (r *KonfluxDefaultTenantReconciler) replaceOwnedLocalQueue(
	ctx context.Context,
	tc *tracking.Client,
	dt *konfluxv1alpha1.KonfluxDefaultTenant,
	existing *tenantsync.LocalQueue,
	desired *tenantsync.LocalQueue,
) (ctrl.Result, metav1.Condition, error) {
	log := logf.FromContext(ctx)
	if err := ensureClusterQueueExists(ctx, r.clusterQueueReader(), desired.Spec.ClusterQueue); err != nil {
		return ctrl.Result{}, metav1.Condition{}, err
	}
	if !metav1.IsControlledBy(existing, dt) {
		return ctrl.Result{}, metav1.Condition{}, fmt.Errorf(
			"refusing LocalQueue replace for %s/%s: not controlled by %s",
			existing.Namespace, existing.Name, dt.Name)
	}

	uid := existing.UID
	log.Info("deleting owned LocalQueue for ClusterQueue replace",
		"namespace", existing.Namespace, "localQueue", existing.Name, "uid", uid)
	if err := r.Delete(ctx, existing, &client.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid},
	}); err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, metav1.Condition{}, fmt.Errorf("delete LocalQueue %s/%s for replace: %w",
			existing.Namespace, existing.Name, err)
	}
	if err := waitLocalQueueGone(ctx, r.localQueueReader(), existing.Namespace, existing.Name, uid); err != nil {
		if isLocalQueueReplaceWaitTimeout(err) {
			var live tenantsync.LocalQueue
			getErr := r.localQueueReader().Get(ctx, types.NamespacedName{
				Name: existing.Name, Namespace: existing.Namespace,
			}, &live)
			if getErr == nil && live.UID == uid {
				// Expected while Kueue's resource-in-use finalizer holds the
				// queue during workload drain — soft-requeue, do not Ready=False.
				log.Info("owned LocalQueue still terminating after replace delete; will retry",
					"namespace", existing.Namespace, "localQueue", existing.Name, "uid", uid,
					"requeueAfter", localQueueAPIRetryInterval)
				return ctrl.Result{RequeueAfter: localQueueAPIRetryInterval},
					localQueueReplacingCondition(existing.Name, uid), nil
			}
			if getErr != nil && !apierrors.IsNotFound(getErr) {
				return ctrl.Result{}, metav1.Condition{}, fmt.Errorf(
					"wait for LocalQueue %s/%s deletion after replace: %w",
					existing.Namespace, existing.Name, getErr)
			}
			// Gone (or different UID) after the poll timed out — proceed to create.
		} else {
			return ctrl.Result{}, metav1.Condition{}, fmt.Errorf(
				"wait for LocalQueue %s/%s deletion after replace: %w",
				existing.Namespace, existing.Name, err)
		}
	}
	return r.createLocalQueue(ctx, tc, dt, desired)
}

func isLocalQueueReplaceWaitTimeout(err error) bool {
	// Prefer wait.Interrupted over comparing ErrWaitTimeout / DeadlineExceeded
	// (ErrWaitTimeout is deprecated; PollUntilContextTimeout returns Interrupted).
	return wait.Interrupted(err)
}

// localQueueReader returns the uncached reader for LocalQueue Gets used to verify
// ownership after a create conflict and deletion, falling back to Client when
// APIReader is unset.
func (r *KonfluxDefaultTenantReconciler) localQueueReader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

// clusterQueueReader returns the uncached reader for ClusterQueue Gets, falling
// back to Client when APIReader is unset (tests).
func (r *KonfluxDefaultTenantReconciler) clusterQueueReader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

func ensureClusterQueueExists(ctx context.Context, reader client.Reader, name string) error {
	var cq tenantsync.ClusterQueue
	err := reader.Get(ctx, types.NamespacedName{Name: name}, &cq)
	if apierrors.IsNotFound(err) {
		// Wrap the NotFound so callers can use apierrors.IsNotFound / soft-requeue.
		return fmt.Errorf("ClusterQueue %q not found; refusing LocalQueue provision: %w", name, err)
	}
	if err != nil {
		return fmt.Errorf("get ClusterQueue %q: %w", name, err)
	}
	return nil
}

func waitLocalQueueGone(ctx context.Context, reader client.Reader, namespace, name string, uid types.UID) error {
	return wait.PollUntilContextTimeout(ctx, localQueueReplacePollInterval, localQueueReplaceWaitTimeout, true,
		func(ctx context.Context) (bool, error) {
			var lq tenantsync.LocalQueue
			err := reader.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, &lq)
			if apierrors.IsNotFound(err) {
				return true, nil
			}
			if err != nil {
				return false, err
			}
			return lq.UID != uid, nil
		})
}

func desiredLocalQueue(name, clusterQueue string) *tenantsync.LocalQueue {
	return &tenantsync.LocalQueue{
		TypeMeta: metav1.TypeMeta{
			APIVersion: tenantsync.GroupVersion.String(),
			Kind:       "LocalQueue",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: DefaultTenantNamespace,
		},
		Spec: tenantsync.LocalQueueSpec{
			ClusterQueue: clusterQueue,
		},
	}
}

// localQueueWatchObjectIfInstalled returns an unstructured LocalQueue watch
// object when the Kueue CRD is discoverable. Skip Owns() when the CRD is absent
// so the controller can start on clusters that do not install Kueue.
func localQueueWatchObjectIfInstalled(mapper meta.RESTMapper) (*unstructured.Unstructured, bool) {
	if mapper == nil {
		return nil, false
	}
	if _, err := mapper.RESTMapping(localQueueGVK.GroupKind(), localQueueGVK.Version); err != nil {
		if !meta.IsNoMatchError(err) {
			logf.Log.Error(err, "failed to resolve Kueue LocalQueue REST mapping; skipping watch registration")
		}
		return nil, false
	}
	lq := &unstructured.Unstructured{}
	lq.SetGroupVersionKind(localQueueGVK)
	return lq, true
}
