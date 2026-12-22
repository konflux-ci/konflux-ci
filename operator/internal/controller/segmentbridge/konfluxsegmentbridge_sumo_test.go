/*
Copyright 2026 Konflux CI.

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

package segmentbridge

import (
	"context"
	"testing"

	"github.com/onsi/gomega"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/constant"
)

func sumoReconciler(t *testing.T, spec konfluxv1alpha1.KonfluxSegmentBridgeSpec) (*KonfluxSegmentBridgeReconciler, *konfluxv1alpha1.KonfluxSegmentBridge) {
	t.Helper()
	g := gomega.NewWithT(t)
	scheme := runtime.NewScheme()
	g.Expect(clientgoscheme.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(gomega.Succeed())
	owner := &konfluxv1alpha1.KonfluxSegmentBridge{ObjectMeta: metav1.ObjectMeta{Name: CRName, UID: types.UID("sumo-owner")}, Spec: spec}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(owner).WithObjects(owner).Build()
	return &KonfluxSegmentBridgeReconciler{Client: cl, Scheme: scheme, ObjectStore: &fakeManifestSource{objects: []client.Object{getSegmentBridgeCronJob(t)}}}, owner
}

func TestSumoDisabledCleanup(t *testing.T) {
	for _, sumo := range []*konfluxv1alpha1.SegmentBridgeSumoSpec{nil, {}, {Enabled: false, Suspend: true}} {
		g := gomega.NewWithT(t)
		ctx := context.Background()
		r, owner := sumoReconciler(t, konfluxv1alpha1.KonfluxSegmentBridgeSpec{Sumo: sumo, SegmentKeySecretRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "missing-key"}, Key: "key"}})
		owned := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "segment-bridge-sumo", Namespace: segmentBridgeNamespace, Labels: map[string]string{constant.KonfluxOwnerLabel: owner.Name}, OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(owner, konfluxv1alpha1.GroupVersion.WithKind("KonfluxSegmentBridge"))}}}
		g.Expect(r.Create(ctx, owned)).To(gomega.Succeed())
		external := owned.DeepCopy()
		external.Name, external.ResourceVersion, external.OwnerReferences = "external", "", nil
		g.Expect(r.Create(ctx, external)).To(gomega.Succeed())
		credentials := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "segment-bridge-sumo-config", Namespace: segmentBridgeNamespace}, Data: map[string][]byte{"SUMO_ACCESS_ID": []byte("private-id"), "SUMO_ACCESS_KEY": []byte("private-key")}}
		g.Expect(r.Create(ctx, credentials)).To(gomega.Succeed())
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKey{Name: CRName}})
		g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("failed to resolve segmentKeySecretRef")))
		g.Expect(apierrors.IsNotFound(r.Get(ctx, client.ObjectKeyFromObject(owned), &batchv1.CronJob{}))).To(gomega.BeTrue())
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(external), &batchv1.CronJob{})).To(gomega.Succeed())
		actual := &corev1.Secret{}
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(credentials), actual)).To(gomega.Succeed())
		g.Expect(actual.Data).To(gomega.Equal(credentials.Data))
		g.Expect(actual.OwnerReferences).To(gomega.BeEmpty())
		g.Expect(r.Get(ctx, client.ObjectKey{Namespace: segmentBridgeNamespace, Name: cronJobName}, &batchv1.CronJob{})).To(gomega.Succeed())
	}
}
