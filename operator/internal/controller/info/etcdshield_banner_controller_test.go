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

package info

import (
	"context"
	"sync"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/yaml"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/testutil"
)

var _ = Describe("KonfluxInfo etcd-shield banner", func() {
	bannerKey := client.ObjectKey{Namespace: infoNamespace, Name: bannerConfigMapName}
	warning := konfluxv1alpha1.BannerItem{Summary: etcdShieldBannerSummary, Type: "warning"}

	createInfo := func(ctx context.Context, banner *konfluxv1alpha1.Banner) *konfluxv1alpha1.KonfluxInfo {
		GinkgoHelper()
		info := &konfluxv1alpha1.KonfluxInfo{
			ObjectMeta: metav1.ObjectMeta{Name: CRName},
			Spec:       konfluxv1alpha1.KonfluxInfoSpec{Banner: banner},
		}
		Expect(k8sClient.Create(ctx, info)).To(Succeed())
		DeferCleanup(testutil.DeleteAndWait, k8sClient, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: bannerKey.Namespace, Name: bannerKey.Name},
		})
		DeferCleanup(testutil.DeleteAndWait, k8sClient, info)
		return info
	}

	startManager := func(state func() EtcdShieldAlertState, events <-chan event.TypedGenericEvent[client.Object]) func() {
		GinkgoHelper()
		mgr := testutil.NewTestManager(testEnv)
		Expect((&KonfluxInfoReconciler{
			Client:                mgr.GetClient(),
			Scheme:                mgr.GetScheme(),
			ObjectStore:           objectStore,
			EtcdShieldAlertState:  state,
			EtcdShieldAlertEvents: events,
		}).SetupWithManager(mgr)).To(Succeed())
		mgrCtx, cancel := context.WithCancel(testEnv.Ctx)
		waitForStop := testutil.StartManagerWithContext(mgrCtx, mgr)
		stop := sync.OnceFunc(func() {
			cancel()
			waitForStop()
		})
		DeferCleanup(stop)
		return stop
	}

	expectBanners := func(ctx context.Context, expected []konfluxv1alpha1.BannerItem, firing bool) {
		GinkgoHelper()
		Eventually(func(g Gomega) {
			cm := &corev1.ConfigMap{}
			g.Expect(k8sClient.Get(ctx, bannerKey, cm)).To(Succeed())
			g.Expect(cm.Data).To(HaveKey("banner-content.yaml"))
			content := cm.Data["banner-content.yaml"]
			if len(expected) == 0 {
				g.Expect(content).To(MatchYAML("[]"))
			} else {
				var items []konfluxv1alpha1.BannerItem
				g.Expect(yaml.Unmarshal([]byte(content), &items)).To(Succeed())
				g.Expect(items).To(Equal(expected))
			}
			if firing {
				g.Expect(cm.Annotations).To(HaveKeyWithValue(etcdShieldBannerAnnotation, "true"))
			} else {
				g.Expect(cm.Annotations).NotTo(HaveKey(etcdShieldBannerAnnotation))
			}
		}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
	}

	notify := func(events chan<- event.TypedGenericEvent[client.Object]) {
		GinkgoHelper()
		Eventually(events).WithTimeout(testutil.EventuallyTimeout).Should(BeSent(event.TypedGenericEvent[client.Object]{
			Object: &metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Name: CRName}},
		}))
	}

	It("reconciles banner transitions and preserves the warning across a restart until the alert resolves", func(ctx context.Context) {
		configured := []konfluxv1alpha1.BannerItem{
			{Summary: "Welcome to Konflux", Type: "info"},
			{Summary: "Scheduled maintenance", Type: "warning", StartTime: "09:00", EndTime: "17:00", TimeZone: "UTC"},
		}
		info := createInfo(ctx, &konfluxv1alpha1.Banner{Items: &configured})
		degraded := append([]konfluxv1alpha1.BannerItem{warning}, configured...)
		var observed atomic.Uint32
		state := func() EtcdShieldAlertState { return EtcdShieldAlertState(observed.Load()) }
		events := make(chan event.TypedGenericEvent[client.Object], 1)
		setState := func(next EtcdShieldAlertState) {
			observed.Store(uint32(next))
			notify(events)
		}
		stop := startManager(state, events)
		expectBanners(ctx, configured, false)

		By("prepending the warning when the alert fires")
		setState(EtcdShieldAlertFiring)
		expectBanners(ctx, degraded, true)

		By("reconstructing the warning from the persisted annotation with no alert result yet")
		stop()
		cm := &corev1.ConfigMap{}
		Expect(k8sClient.Get(ctx, bannerKey, cm)).To(Succeed())
		cm.Data["banner-content.yaml"] = "[]"
		Expect(k8sClient.Update(ctx, cm)).To(Succeed())
		observed.Store(uint32(EtcdShieldAlertUnknown))
		stop = startManager(state, events)
		expectBanners(ctx, degraded, true)

		By("restoring the configured banners when the alert resolves")
		setState(EtcdShieldAlertResolved)
		expectBanners(ctx, configured, false)
		stored := &konfluxv1alpha1.KonfluxInfo{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(info), stored)).To(Succeed())
		Expect(stored.Spec).To(Equal(info.Spec))

		By("removing an active warning when the feature is disabled")
		setState(EtcdShieldAlertFiring)
		expectBanners(ctx, degraded, true)
		stop()
		startManager(nil, nil)
		expectBanners(ctx, configured, false)
	})

	DescribeTable("renders the warning and restores an empty list without configured banners",
		func(ctx context.Context, banner *konfluxv1alpha1.Banner) {
			createInfo(ctx, banner)
			var observed atomic.Uint32
			observed.Store(uint32(EtcdShieldAlertFiring))
			events := make(chan event.TypedGenericEvent[client.Object], 1)
			startManager(func() EtcdShieldAlertState { return EtcdShieldAlertState(observed.Load()) }, events)
			expectBanners(ctx, []konfluxv1alpha1.BannerItem{warning}, true)

			observed.Store(uint32(EtcdShieldAlertResolved))
			notify(events)
			expectBanners(ctx, []konfluxv1alpha1.BannerItem{}, false)
		},
		Entry("when the banner is omitted", (*konfluxv1alpha1.Banner)(nil)),
		Entry("when the list is omitted", &konfluxv1alpha1.Banner{}),
		Entry("when the list is explicitly empty", &konfluxv1alpha1.Banner{Items: &[]konfluxv1alpha1.BannerItem{}}),
	)
})
