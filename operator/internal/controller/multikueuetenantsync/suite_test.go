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

package multikueuetenantsync

import (
	"context"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/testutil"
	"github.com/konflux-ci/konflux-ci/operator/pkg/manifests"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tenantsync"
)

var (
	ctx         context.Context
	k8sClient   client.Client
	objectStore *manifests.ObjectStore
	testEnv     *testutil.TestEnv
)

func TestMultiKueueTenantSync(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "MultiKueueTenantSync Controller Suite")
}

var _ = BeforeSuite(func() {
	testEnv = testutil.SetupTestEnv("../../..")
	ctx = testEnv.Ctx
	k8sClient = testEnv.K8sClient
	objectStore = testEnv.ObjectStore

	mgr := testutil.NewTestManager(testEnv)
	Expect((&KonfluxMultiKueueTenantSyncReconciler{
		Client:        mgr.GetClient(),
		Scheme:        mgr.GetScheme(),
		APIReader:     mgr.GetAPIReader(),
		ObjectStore:   objectStore,
		operatorImage: "localhost/konflux-operator:test",
	}).SetupWithManager(mgr)).To(Succeed())
	testutil.StartManager(testEnv, mgr)
})

var _ = AfterSuite(func() {
	testutil.TeardownTestEnv(testEnv)
})

var _ = Describe("KonfluxMultiKueueTenantSync Controller", func() {
	It("rejects a CR with no spokeKubeconfigSecretRefs", func() {
		cr := &konfluxv1alpha1.KonfluxMultiKueueTenantSync{
			ObjectMeta: metav1.ObjectMeta{Name: CRName},
			Spec:       konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{},
		}
		err := k8sClient.Create(ctx, cr)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("spokeKubeconfigSecretRefs"))
	})

	It("registers SetupWithManager and reconciles a CR with a spoke ref", func() {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: tenantSyncNamespace}}
		Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, ns))).To(Succeed())

		spokeSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "spoke-a", Namespace: tenantSyncNamespace},
			Data:       map[string][]byte{tenantsync.SpokeKubeconfigFileName: []byte("kc")},
		}
		Expect(k8sClient.Create(ctx, spokeSecret)).To(Succeed())
		DeferCleanup(func() {
			_ = k8sClient.Delete(ctx, spokeSecret)
		})

		cr := &konfluxv1alpha1.KonfluxMultiKueueTenantSync{
			ObjectMeta: metav1.ObjectMeta{Name: CRName},
			Spec: konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
				SpokeKubeconfigSecretRefs: []konfluxv1alpha1.SpokeKubeconfigSecretRef{
					{Name: "spoke-a", SpokeName: "spoke-a"},
				},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		// Envtest has no GC: delete parent first, then owned cluster-scoped RBAC.
		testutil.DeferCleanupParentAndChildren(k8sClient, cr,
			&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: cronJobName}},
			&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: cronJobName}},
		)

		Eventually(func(g Gomega) {
			updated := &konfluxv1alpha1.KonfluxMultiKueueTenantSync{}
			g.Expect(k8sClient.Get(ctx, client.ObjectKey{Name: CRName}, updated)).To(Succeed())
			g.Expect(updated.Status.Conditions).NotTo(BeEmpty())
		}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
	})
})
