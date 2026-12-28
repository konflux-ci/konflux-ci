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

package condition

import (
	"context"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/constant"
)

var _ = Describe("Conditions Helper Functions", func() {
	Describe("SetOverallReadyCondition", func() {
		var testObject *konfluxv1alpha1.KonfluxRBAC

		BeforeEach(func() {
			// Use KonfluxRBAC as a test object since it implements ConditionAccessor
			testObject = &konfluxv1alpha1.KonfluxRBAC{
				ObjectMeta: metav1.ObjectMeta{
					Name:       "test-rbac",
					Namespace:  "default",
					Generation: 1,
				},
			}
		})

		Context("when components have deployments", func() {
			It("should set Ready condition with deployment count when all deployments are ready", func() {
				summary := DeploymentStatusSummary{
					AllReady:      true,
					TotalCount:    3,
					NotReadyNames: []string{},
				}

				SetOverallReadyCondition(testObject, summary)

				condition := apimeta.FindStatusCondition(testObject.GetConditions(), TypeReady)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionTrue))
				Expect(condition.Reason).To(Equal("AllComponentsReady"))
				Expect(condition.Message).To(Equal("All 3 deployments are ready"))
				Expect(condition.ObservedGeneration).To(Equal(int64(1)))
			})

			It("should set Ready condition with deployment count when multiple deployments are ready", func() {
				summary := DeploymentStatusSummary{
					AllReady:      true,
					TotalCount:    5,
					NotReadyNames: []string{},
				}

				SetOverallReadyCondition(testObject, summary)

				condition := apimeta.FindStatusCondition(testObject.GetConditions(), TypeReady)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionTrue))
				Expect(condition.Message).To(Equal("All 5 deployments are ready"))
			})

			It("should set NotReady condition when some deployments are not ready", func() {
				summary := DeploymentStatusSummary{
					AllReady:      false,
					TotalCount:    3,
					NotReadyNames: []string{"deployment-1", "deployment-2"},
				}

				SetOverallReadyCondition(testObject, summary)

				condition := apimeta.FindStatusCondition(testObject.GetConditions(), TypeReady)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionFalse))
				Expect(condition.Reason).To(Equal("ComponentsNotReady"))
				Expect(condition.Message).To(Equal("Deployments not ready: [deployment-1 deployment-2]"))
			})
		})

		Context("when components have no deployments", func() {
			It("should set Ready condition with descriptive message for zero deployments", func() {
				summary := DeploymentStatusSummary{
					AllReady:      true,
					TotalCount:    0,
					NotReadyNames: []string{},
				}

				SetOverallReadyCondition(testObject, summary)

				condition := apimeta.FindStatusCondition(testObject.GetConditions(), TypeReady)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionTrue))
				Expect(condition.Reason).To(Equal("AllComponentsReady"))
				Expect(condition.Message).To(Equal("Component ready (no deployments to track)"))
				Expect(condition.ObservedGeneration).To(Equal(int64(1)))
			})

			It("should use the correct message format instead of 'All 0 deployments are ready'", func() {
				summary := DeploymentStatusSummary{
					AllReady:   true,
					TotalCount: 0,
				}

				SetOverallReadyCondition(testObject, summary)

				condition := apimeta.FindStatusCondition(testObject.GetConditions(), TypeReady)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Message).NotTo(Equal("All 0 deployments are ready"))
				Expect(condition.Message).To(Equal("Component ready (no deployments to track)"))
			})
		})
	})

	Describe("SetCondition", func() {
		var testObject *konfluxv1alpha1.KonfluxRBAC

		BeforeEach(func() {
			testObject = &konfluxv1alpha1.KonfluxRBAC{
				ObjectMeta: metav1.ObjectMeta{
					Name:       "test-rbac",
					Namespace:  "default",
					Generation: 5,
				},
			}
		})

		It("should add a new condition", func() {
			SetCondition(testObject, metav1.Condition{
				Type:    "Ready",
				Status:  metav1.ConditionTrue,
				Reason:  "TestReason",
				Message: "Test message",
			})

			conditions := testObject.GetConditions()
			Expect(conditions).To(HaveLen(1))
			Expect(conditions[0].Type).To(Equal("Ready"))
			Expect(conditions[0].Status).To(Equal(metav1.ConditionTrue))
			Expect(conditions[0].Reason).To(Equal("TestReason"))
			Expect(conditions[0].Message).To(Equal("Test message"))
			Expect(conditions[0].ObservedGeneration).To(Equal(int64(5)))
		})

		It("should update an existing condition", func() {
			// Add initial condition
			SetCondition(testObject, metav1.Condition{
				Type:    "Ready",
				Status:  metav1.ConditionFalse,
				Reason:  "InitialReason",
				Message: "Initial message",
			})

			// Update the condition
			SetCondition(testObject, metav1.Condition{
				Type:    "Ready",
				Status:  metav1.ConditionTrue,
				Reason:  "UpdatedReason",
				Message: "Updated message",
			})

			conditions := testObject.GetConditions()
			Expect(conditions).To(HaveLen(1))
			Expect(conditions[0].Status).To(Equal(metav1.ConditionTrue))
			Expect(conditions[0].Reason).To(Equal("UpdatedReason"))
			Expect(conditions[0].Message).To(Equal("Updated message"))
		})
	})

	Describe("IsConditionTrue", func() {
		var testObject *konfluxv1alpha1.KonfluxRBAC

		BeforeEach(func() {
			testObject = &konfluxv1alpha1.KonfluxRBAC{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-rbac",
					Namespace: "default",
				},
			}
		})

		It("should return true when condition exists and status is True", func() {
			SetCondition(testObject, metav1.Condition{
				Type:   "Ready",
				Status: metav1.ConditionTrue,
				Reason: "AllReady",
			})

			Expect(IsConditionTrue(testObject, "Ready")).To(BeTrue())
		})

		It("should return false when condition exists but status is False", func() {
			SetCondition(testObject, metav1.Condition{
				Type:   "Ready",
				Status: metav1.ConditionFalse,
				Reason: "NotReady",
			})

			Expect(IsConditionTrue(testObject, "Ready")).To(BeFalse())
		})

		It("should return false when condition does not exist", func() {
			Expect(IsConditionTrue(testObject, "NonExistent")).To(BeFalse())
		})
	})

	Describe("AggregateReadiness", func() {
		It("should return true when all sub-CRs are ready", func() {
			subCRStatuses := []SubCRStatus{
				{Name: "component-1", Ready: true},
				{Name: "component-2", Ready: true},
				{Name: "component-3", Ready: true},
			}

			allReady, notReadyReasons := AggregateReadiness(subCRStatuses)

			Expect(allReady).To(BeTrue())
			Expect(notReadyReasons).To(BeEmpty())
		})

		It("should return false and reasons when some sub-CRs are not ready", func() {
			subCRStatuses := []SubCRStatus{
				{Name: "component-1", Ready: true},
				{Name: "component-2", Ready: false},
				{Name: "component-3", Ready: false},
			}

			allReady, notReadyReasons := AggregateReadiness(subCRStatuses)

			Expect(allReady).To(BeFalse())
			Expect(notReadyReasons).To(HaveLen(2))
			Expect(notReadyReasons).To(ContainElement("component-2 is not ready"))
			Expect(notReadyReasons).To(ContainElement("component-3 is not ready"))
		})

		It("should return not ready when sub-CR list is empty", func() {
			subCRStatuses := []SubCRStatus{}

			allReady, notReadyReasons := AggregateReadiness(subCRStatuses)

			Expect(allReady).To(BeFalse())
			Expect(notReadyReasons).To(HaveLen(1))
			Expect(notReadyReasons[0]).To(Equal("no components are enabled"))
		})
	})

	Describe("SetAggregatedReadyCondition", func() {
		var testObject *konfluxv1alpha1.KonfluxRBAC

		BeforeEach(func() {
			testObject = &konfluxv1alpha1.KonfluxRBAC{
				ObjectMeta: metav1.ObjectMeta{
					Name:       "test-rbac",
					Namespace:  "default",
					Generation: 1,
				},
			}
		})

		It("should set Ready condition when all components are ready", func() {
			subCRStatuses := []SubCRStatus{
				{Name: "component-1", Ready: true},
				{Name: "component-2", Ready: true},
			}

			SetAggregatedReadyCondition(testObject, subCRStatuses)

			condition := apimeta.FindStatusCondition(testObject.GetConditions(), TypeReady)
			Expect(condition).NotTo(BeNil())
			Expect(condition.Status).To(Equal(metav1.ConditionTrue))
			Expect(condition.Reason).To(Equal("AllComponentsReady"))
			Expect(condition.Message).To(Equal("All 2 components are ready"))
		})

		It("should set NotReady condition when some components are not ready", func() {
			subCRStatuses := []SubCRStatus{
				{Name: "component-1", Ready: true},
				{Name: "component-2", Ready: false},
			}

			SetAggregatedReadyCondition(testObject, subCRStatuses)

			condition := apimeta.FindStatusCondition(testObject.GetConditions(), TypeReady)
			Expect(condition).NotTo(BeNil())
			Expect(condition.Status).To(Equal(metav1.ConditionFalse))
			Expect(condition.Reason).To(Equal("ComponentsNotReady"))
			Expect(condition.Message).To(ContainSubstring("component-2 is not ready"))
		})

		It("should set Ready to True when all components are ready, even with Unknown dependency condition", func() {
			// Simulate a scenario where a dependency check failed (Unknown status)
			// but all sub-CRs are ready. Ready should be True based on sub-CR statuses.
			SetCondition(testObject, metav1.Condition{
				Type:    "DependencyAvailable",
				Status:  metav1.ConditionUnknown,
				Reason:  "DependencyCheckFailed",
				Message: "Failed to check dependency availability",
			})

			subCRStatuses := []SubCRStatus{
				{Name: "component-1", Ready: true},
				{Name: "component-2", Ready: true},
			}

			SetAggregatedReadyCondition(testObject, subCRStatuses)

			// Ready should be True because all sub-CRs are ready
			// Unknown dependency status should not block Ready
			readyCondition := apimeta.FindStatusCondition(testObject.GetConditions(), TypeReady)
			Expect(readyCondition).NotTo(BeNil())
			Expect(readyCondition.Status).To(Equal(metav1.ConditionTrue))
			Expect(readyCondition.Reason).To(Equal("AllComponentsReady"))
			Expect(readyCondition.Message).To(Equal("All 2 components are ready"))

			// Verify the Unknown dependency condition is still present
			dependencyCondition := apimeta.FindStatusCondition(testObject.GetConditions(), "DependencyAvailable")
			Expect(dependencyCondition).NotTo(BeNil())
			Expect(dependencyCondition.Status).To(Equal(metav1.ConditionUnknown))
		})

		It("should set Ready to False when dependency condition is False, even if all components are ready", func() {
			// Simulate a scenario where a dependency is explicitly missing (False status)
			// Ready should be False even if all sub-CRs are ready.
			SetCondition(testObject, metav1.Condition{
				Type:    "DependencyAvailable",
				Status:  metav1.ConditionFalse,
				Reason:  "DependencyMissing",
				Message: "Required dependency is not installed",
			})

			subCRStatuses := []SubCRStatus{
				{Name: "component-1", Ready: true},
				{Name: "component-2", Ready: true},
			}

			SetAggregatedReadyCondition(testObject, subCRStatuses)

			// Ready should be True initially based on sub-CRs
			readyCondition := apimeta.FindStatusCondition(testObject.GetConditions(), TypeReady)
			Expect(readyCondition).NotTo(BeNil())
			Expect(readyCondition.Status).To(Equal(metav1.ConditionTrue))
			Expect(readyCondition.Reason).To(Equal("AllComponentsReady"))

			// Now test the override logic
			OverrideReadyIfDependencyFalse(testObject, []DependencyOverride{
				{
					ConditionType: "DependencyAvailable",
					Reason:        "DependencyMissing",
					Message:       "Required dependency is not installed",
				},
			})

			// Ready should now be False due to dependency override
			readyCondition = apimeta.FindStatusCondition(testObject.GetConditions(), TypeReady)
			Expect(readyCondition).NotTo(BeNil())
			Expect(readyCondition.Status).To(Equal(metav1.ConditionFalse))
			Expect(readyCondition.Reason).To(Equal("DependencyMissing"))
			Expect(readyCondition.Message).To(Equal("Required dependency is not installed"))
		})

		It("should set Ready to False with NoComponentsEnabled when sub-CR list is empty", func() {
			subCRStatuses := []SubCRStatus{}

			SetAggregatedReadyCondition(testObject, subCRStatuses)

			readyCondition := apimeta.FindStatusCondition(testObject.GetConditions(), TypeReady)
			Expect(readyCondition).NotTo(BeNil())
			Expect(readyCondition.Status).To(Equal(metav1.ConditionFalse))
			Expect(readyCondition.Reason).To(Equal("NoComponentsEnabled"))
			Expect(readyCondition.Message).To(Equal("No components are enabled"))
		})
	})

	Describe("OverrideReadyIfDependencyFalse", func() {
		var testObject *konfluxv1alpha1.KonfluxRBAC

		BeforeEach(func() {
			testObject = &konfluxv1alpha1.KonfluxRBAC{
				ObjectMeta: metav1.ObjectMeta{
					Name:       "test-rbac",
					Namespace:  "default",
					Generation: 1,
				},
			}
		})

		It("should override Ready to False when dependency condition is False", func() {
			// Set Ready to True first
			SetCondition(testObject, metav1.Condition{
				Type:    TypeReady,
				Status:  metav1.ConditionTrue,
				Reason:  ReasonAllComponentsReady,
				Message: "All components are ready",
			})

			// Set dependency condition to False
			SetCondition(testObject, metav1.Condition{
				Type:    "CertManagerAvailable",
				Status:  metav1.ConditionFalse,
				Reason:  ReasonCertManagerNotInstalled,
				Message: "cert-manager is not installed",
			})

			OverrideReadyIfDependencyFalse(testObject, []DependencyOverride{
				{
					ConditionType: "CertManagerAvailable",
					Reason:        ReasonCertManagerNotInstalled,
					Message:       "cert-manager CRDs are not installed",
				},
			})

			readyCondition := apimeta.FindStatusCondition(testObject.GetConditions(), TypeReady)
			Expect(readyCondition).NotTo(BeNil())
			Expect(readyCondition.Status).To(Equal(metav1.ConditionFalse))
			Expect(readyCondition.Reason).To(Equal(ReasonCertManagerNotInstalled))
			Expect(readyCondition.Message).To(Equal("cert-manager CRDs are not installed"))
		})

		It("should not override Ready when dependency condition is Unknown", func() {
			// Set Ready to True first
			SetCondition(testObject, metav1.Condition{
				Type:    TypeReady,
				Status:  metav1.ConditionTrue,
				Reason:  ReasonAllComponentsReady,
				Message: "All components are ready",
			})

			// Set dependency condition to Unknown
			SetCondition(testObject, metav1.Condition{
				Type:    "CertManagerAvailable",
				Status:  metav1.ConditionUnknown,
				Reason:  ReasonCertManagerInstallationCheckFailed,
				Message: "Failed to check cert-manager availability",
			})

			OverrideReadyIfDependencyFalse(testObject, []DependencyOverride{
				{
					ConditionType: "CertManagerAvailable",
					Reason:        ReasonCertManagerNotInstalled,
					Message:       "cert-manager CRDs are not installed",
				},
			})

			// Ready should remain True
			readyCondition := apimeta.FindStatusCondition(testObject.GetConditions(), TypeReady)
			Expect(readyCondition).NotTo(BeNil())
			Expect(readyCondition.Status).To(Equal(metav1.ConditionTrue))
			Expect(readyCondition.Reason).To(Equal(ReasonAllComponentsReady))
		})

		It("should not override Ready when dependency condition is True", func() {
			// Set Ready to True first
			SetCondition(testObject, metav1.Condition{
				Type:    TypeReady,
				Status:  metav1.ConditionTrue,
				Reason:  ReasonAllComponentsReady,
				Message: "All components are ready",
			})

			// Set dependency condition to True
			SetCondition(testObject, metav1.Condition{
				Type:    "CertManagerAvailable",
				Status:  metav1.ConditionTrue,
				Reason:  "CertManagerInstalled",
				Message: "cert-manager is installed",
			})

			OverrideReadyIfDependencyFalse(testObject, []DependencyOverride{
				{
					ConditionType: "CertManagerAvailable",
					Reason:        ReasonCertManagerNotInstalled,
					Message:       "cert-manager CRDs are not installed",
				},
			})

			// Ready should remain True
			readyCondition := apimeta.FindStatusCondition(testObject.GetConditions(), TypeReady)
			Expect(readyCondition).NotTo(BeNil())
			Expect(readyCondition.Status).To(Equal(metav1.ConditionTrue))
			Expect(readyCondition.Reason).To(Equal(ReasonAllComponentsReady))
		})

		It("should not override Ready when dependency condition does not exist", func() {
			// Set Ready to True first
			SetCondition(testObject, metav1.Condition{
				Type:    TypeReady,
				Status:  metav1.ConditionTrue,
				Reason:  ReasonAllComponentsReady,
				Message: "All components are ready",
			})

			OverrideReadyIfDependencyFalse(testObject, []DependencyOverride{
				{
					ConditionType: "CertManagerAvailable",
					Reason:        ReasonCertManagerNotInstalled,
					Message:       "cert-manager CRDs are not installed",
				},
			})

			// Ready should remain True
			readyCondition := apimeta.FindStatusCondition(testObject.GetConditions(), TypeReady)
			Expect(readyCondition).NotTo(BeNil())
			Expect(readyCondition.Status).To(Equal(metav1.ConditionTrue))
			Expect(readyCondition.Reason).To(Equal(ReasonAllComponentsReady))
		})

		It("should override with first False dependency when multiple dependencies are provided", func() {
			// Set Ready to True first
			SetCondition(testObject, metav1.Condition{
				Type:    TypeReady,
				Status:  metav1.ConditionTrue,
				Reason:  ReasonAllComponentsReady,
				Message: "All components are ready",
			})

			// Set multiple dependency conditions to False
			SetCondition(testObject, metav1.Condition{
				Type:    "Dependency1Available",
				Status:  metav1.ConditionFalse,
				Reason:  "Dependency1Missing",
				Message: "Dependency 1 is not installed",
			})
			SetCondition(testObject, metav1.Condition{
				Type:    "Dependency2Available",
				Status:  metav1.ConditionFalse,
				Reason:  "Dependency2Missing",
				Message: "Dependency 2 is not installed",
			})

			OverrideReadyIfDependencyFalse(testObject, []DependencyOverride{
				{
					ConditionType: "Dependency1Available",
					Reason:        "Dependency1Missing",
					Message:       "Dependency 1 is not installed",
				},
				{
					ConditionType: "Dependency2Available",
					Reason:        "Dependency2Missing",
					Message:       "Dependency 2 is not installed",
				},
			})

			// Ready should be False with first dependency's reason/message
			readyCondition := apimeta.FindStatusCondition(testObject.GetConditions(), TypeReady)
			Expect(readyCondition).NotTo(BeNil())
			Expect(readyCondition.Status).To(Equal(metav1.ConditionFalse))
			Expect(readyCondition.Reason).To(Equal("Dependency1Missing"))
			Expect(readyCondition.Message).To(Equal("Dependency 1 is not installed"))
		})
	})

	Describe("SetFailedCondition", func() {
		var testObject *konfluxv1alpha1.KonfluxRBAC

		BeforeEach(func() {
			testObject = &konfluxv1alpha1.KonfluxRBAC{
				ObjectMeta: metav1.ObjectMeta{
					Name:       "test-rbac",
					Namespace:  "default",
					Generation: 1,
				},
			}
		})

		It("should set a failed condition with error message", func() {
			testErr := fmt.Errorf("something went wrong")

			SetFailedCondition(testObject, TypeReady, "ReconciliationFailed", testErr)

			condition := apimeta.FindStatusCondition(testObject.GetConditions(), TypeReady)
			Expect(condition).NotTo(BeNil())
			Expect(condition.Status).To(Equal(metav1.ConditionFalse))
			Expect(condition.Reason).To(Equal("ReconciliationFailed"))
			Expect(condition.Message).To(Equal("something went wrong"))
		})
	})

	Describe("CopySubCRStatus", func() {
		var parent *konfluxv1alpha1.Konflux
		var subCR *konfluxv1alpha1.KonfluxBuildService
		var originalTime metav1.Time

		BeforeEach(func() {
			// Set a fixed time in the past for the original condition
			originalTime = metav1.NewTime(metav1.Now().Add(-1 * 60 * 60 * 1000000000)) // 1 hour ago

			parent = &konfluxv1alpha1.Konflux{
				ObjectMeta: metav1.ObjectMeta{
					Name:       "test-konflux",
					Generation: 1,
				},
			}

			subCR = &konfluxv1alpha1.KonfluxBuildService{
				ObjectMeta: metav1.ObjectMeta{
					Name:       "test-build-service",
					Generation: 1,
				},
			}
		})

		It("should preserve LastTransitionTime when status hasn't changed", func() {
			// Simulate a previous reconcile: parent already has a condition from sub-CR
			parent.Status.Conditions = []metav1.Condition{
				{
					Type:               "build-service.Ready",
					Status:             metav1.ConditionTrue,
					Reason:             "AllComponentsReady",
					Message:            "All components are ready",
					LastTransitionTime: originalTime,
					ObservedGeneration: 1,
				},
			}

			// Sub-CR has the same status (True -> True, no change)
			subCR.Status.Conditions = []metav1.Condition{
				{
					Type:               "Ready",
					Status:             metav1.ConditionTrue,
					Reason:             "AllComponentsReady",
					Message:            "All components are ready",
					LastTransitionTime: metav1.Now(), // Sub-CR's own LastTransitionTime (irrelevant)
					ObservedGeneration: 1,
				},
			}

			// Call CopySubCRStatus - this simulates a subsequent reconcile
			CopySubCRStatus(parent, subCR, "build-service")

			// The key assertion: LastTransitionTime should NOT change because
			// the status (ConditionTrue) hasn't changed
			condition := apimeta.FindStatusCondition(parent.GetConditions(), "build-service.Ready")
			Expect(condition).NotTo(BeNil())
			Expect(condition.Status).To(Equal(metav1.ConditionTrue))
			Expect(condition.LastTransitionTime).To(Equal(originalTime),
				"LastTransitionTime should be preserved when status hasn't changed. "+
					"BUG: If this fails, it means CopySubCRStatus is resetting LastTransitionTime "+
					"on every call, which causes infinite reconcile loops.")
		})

		It("should update LastTransitionTime when status changes", func() {
			// Parent has an existing condition with status True
			parent.Status.Conditions = []metav1.Condition{
				{
					Type:               "build-service.Ready",
					Status:             metav1.ConditionTrue,
					Reason:             "AllComponentsReady",
					Message:            "All components are ready",
					LastTransitionTime: originalTime,
					ObservedGeneration: 1,
				},
			}

			// Sub-CR now has status False (a real change)
			subCR.Status.Conditions = []metav1.Condition{
				{
					Type:               "Ready",
					Status:             metav1.ConditionFalse,
					Reason:             "ComponentNotReady",
					Message:            "Deployment not ready",
					LastTransitionTime: metav1.Now(),
					ObservedGeneration: 1,
				},
			}

			CopySubCRStatus(parent, subCR, "build-service")

			condition := apimeta.FindStatusCondition(parent.GetConditions(), "build-service.Ready")
			Expect(condition).NotTo(BeNil())
			Expect(condition.Status).To(Equal(metav1.ConditionFalse))
			// LastTransitionTime SHOULD be updated because status changed
			Expect(condition.LastTransitionTime).NotTo(Equal(originalTime),
				"LastTransitionTime should be updated when status changes from True to False")
		})

		It("should copy conditions with correct prefix", func() {
			subCR.Status.Conditions = []metav1.Condition{
				{
					Type:               "Ready",
					Status:             metav1.ConditionTrue,
					Reason:             "AllReady",
					Message:            "All ready",
					LastTransitionTime: metav1.Now(),
				},
				{
					Type:               "default/deployment-1",
					Status:             metav1.ConditionTrue,
					Reason:             "DeploymentReady",
					Message:            "Deployment ready",
					LastTransitionTime: metav1.Now(),
				},
			}

			CopySubCRStatus(parent, subCR, "build-service")

			// Check prefixed conditions exist
			readyCond := apimeta.FindStatusCondition(parent.GetConditions(), "build-service.Ready")
			Expect(readyCond).NotTo(BeNil())

			// Slashes should be replaced with dots
			deploymentCond := apimeta.FindStatusCondition(parent.GetConditions(), "build-service.default.deployment-1")
			Expect(deploymentCond).NotTo(BeNil())
		})

		It("should return correct ready status", func() {
			subCR.Status.Conditions = []metav1.Condition{
				{
					Type:               "Ready",
					Status:             metav1.ConditionTrue,
					Reason:             "AllReady",
					LastTransitionTime: metav1.Now(),
				},
			}

			status := CopySubCRStatus(parent, subCR, "build-service")

			Expect(status.Name).To(Equal("build-service"))
			Expect(status.Ready).To(BeTrue())
		})

		It("should remove stale conditions for sub-CR", func() {
			// Parent has old conditions from a previous state
			parent.Status.Conditions = []metav1.Condition{
				{
					Type:               "build-service.Ready",
					Status:             metav1.ConditionTrue,
					LastTransitionTime: originalTime,
				},
				{
					Type:               "build-service.old-deployment",
					Status:             metav1.ConditionTrue,
					LastTransitionTime: originalTime,
				},
				{
					Type:               "other-component.Ready", // Different component, should be kept
					Status:             metav1.ConditionTrue,
					LastTransitionTime: originalTime,
				},
			}

			// Sub-CR only has Ready condition now (old-deployment is gone)
			subCR.Status.Conditions = []metav1.Condition{
				{
					Type:               "Ready",
					Status:             metav1.ConditionTrue,
					Reason:             "AllReady",
					LastTransitionTime: metav1.Now(),
				},
			}

			CopySubCRStatus(parent, subCR, "build-service")

			// build-service.Ready should exist
			Expect(apimeta.FindStatusCondition(parent.GetConditions(), "build-service.Ready")).NotTo(BeNil())
			// build-service.old-deployment should be removed
			Expect(apimeta.FindStatusCondition(parent.GetConditions(), "build-service.old-deployment")).To(BeNil())
			// other-component.Ready should still exist
			Expect(apimeta.FindStatusCondition(parent.GetConditions(), "other-component.Ready")).NotTo(BeNil())
		})
	})

	Describe("UpdateComponentStatuses with WithExtraConditions", func() {
		var (
			testCR *konfluxv1alpha1.KonfluxCertManager
			scheme *runtime.Scheme
		)

		BeforeEach(func() {
			scheme = runtime.NewScheme()
			Expect(appsv1.AddToScheme(scheme)).To(Succeed())
			Expect(konfluxv1alpha1.AddToScheme(scheme)).To(Succeed())

			testCR = &konfluxv1alpha1.KonfluxCertManager{
				ObjectMeta: metav1.ObjectMeta{
					Name:       "test-cert-manager",
					Generation: 1,
				},
			}
		})

		It("should set extra conditions on the CR", func() {
			cl := fake.NewClientBuilder().WithScheme(scheme).Build()

			extraCond := metav1.Condition{
				Type:    constant.ConditionTypeClusterCABundleDistributed,
				Status:  metav1.ConditionTrue,
				Reason:  ReasonBundleDistributed,
				Message: "Trust-manager Bundle applied successfully",
			}

			err := UpdateComponentStatuses(context.Background(), cl, testCR, WithExtraConditions(extraCond))
			Expect(err).NotTo(HaveOccurred())

			cond := apimeta.FindStatusCondition(testCR.GetConditions(), constant.ConditionTypeClusterCABundleDistributed)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionTrue))
			Expect(cond.Reason).To(Equal(ReasonBundleDistributed))
		})

		It("should preserve extra conditions across stale-condition cleanup", func() {
			cl := fake.NewClientBuilder().WithScheme(scheme).Build()

			// Pre-set a stale condition that should be cleaned up
			testCR.Status.Conditions = []metav1.Condition{
				{
					Type:               "old-namespace/old-deployment",
					Status:             metav1.ConditionTrue,
					Reason:             "DeploymentReady",
					LastTransitionTime: metav1.Now(),
				},
			}

			extraCond := metav1.Condition{
				Type:    constant.ConditionTypeClusterCABundleDistributed,
				Status:  metav1.ConditionFalse,
				Reason:  ReasonBundleDistributionDisabled,
				Message: "Distribution is disabled by configuration",
			}

			err := UpdateComponentStatuses(context.Background(), cl, testCR, WithExtraConditions(extraCond))
			Expect(err).NotTo(HaveOccurred())

			// Extra condition should be preserved
			bundleCond := apimeta.FindStatusCondition(testCR.GetConditions(), constant.ConditionTypeClusterCABundleDistributed)
			Expect(bundleCond).NotTo(BeNil())
			Expect(bundleCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(bundleCond.Reason).To(Equal(ReasonBundleDistributionDisabled))

			// Stale deployment condition should be removed
			staleCond := apimeta.FindStatusCondition(testCR.GetConditions(), "old-namespace/old-deployment")
			Expect(staleCond).To(BeNil(), "stale deployment condition should be cleaned up")

			// Ready condition should be set
			readyCond := apimeta.FindStatusCondition(testCR.GetConditions(), TypeReady)
			Expect(readyCond).NotTo(BeNil())
		})

		It("should preserve LastTransitionTime of extra conditions when status is unchanged", func() {
			cl := fake.NewClientBuilder().WithScheme(scheme).Build()

			originalTime := metav1.NewTime(metav1.Now().Add(-1 * 60 * 60 * 1000000000))

			// Pre-set the extra condition with an old timestamp
			testCR.Status.Conditions = []metav1.Condition{
				{
					Type:               constant.ConditionTypeClusterCABundleDistributed,
					Status:             metav1.ConditionTrue,
					Reason:             ReasonBundleDistributed,
					Message:            "Trust-manager Bundle applied successfully",
					LastTransitionTime: originalTime,
					ObservedGeneration: 1,
				},
			}

			// Call with the same status (True -> True)
			extraCond := metav1.Condition{
				Type:    constant.ConditionTypeClusterCABundleDistributed,
				Status:  metav1.ConditionTrue,
				Reason:  ReasonBundleDistributed,
				Message: "Trust-manager Bundle applied successfully",
			}

			err := UpdateComponentStatuses(context.Background(), cl, testCR, WithExtraConditions(extraCond))
			Expect(err).NotTo(HaveOccurred())

			cond := apimeta.FindStatusCondition(testCR.GetConditions(), constant.ConditionTypeClusterCABundleDistributed)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionTrue))
			Expect(cond.LastTransitionTime).To(Equal(originalTime),
				"LastTransitionTime should be preserved when status hasn't changed")
		})

		It("should work with no extra conditions (backward compatibility)", func() {
			cl := fake.NewClientBuilder().WithScheme(scheme).Build()

			err := UpdateComponentStatuses(context.Background(), cl, testCR)
			Expect(err).NotTo(HaveOccurred())

			readyCond := apimeta.FindStatusCondition(testCR.GetConditions(), TypeReady)
			Expect(readyCond).NotTo(BeNil())
			Expect(readyCond.Status).To(Equal(metav1.ConditionTrue))
			Expect(readyCond.Message).To(Equal("Component ready (no deployments to track)"))
		})

		It("should handle extra conditions alongside real deployments", func() {
			deployment := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-deployment",
					Namespace: "cert-manager",
					Labels:    map[string]string{constant.KonfluxOwnerLabel: "test-cert-manager"},
				},
				Status: appsv1.DeploymentStatus{
					Replicas:        1,
					ReadyReplicas:   1,
					UpdatedReplicas: 1,
				},
			}
			cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(deployment).Build()

			extraCond := metav1.Condition{
				Type:    constant.ConditionTypeClusterCABundleDistributed,
				Status:  metav1.ConditionTrue,
				Reason:  ReasonBundleDistributed,
				Message: "Bundle applied",
			}

			err := UpdateComponentStatuses(context.Background(), cl, testCR, WithExtraConditions(extraCond))
			Expect(err).NotTo(HaveOccurred())

			// Deployment condition should be set
			deployCond := apimeta.FindStatusCondition(testCR.GetConditions(), "cert-manager/test-deployment")
			Expect(deployCond).NotTo(BeNil())
			Expect(deployCond.Status).To(Equal(metav1.ConditionTrue))

			// Extra condition should be set
			bundleCond := apimeta.FindStatusCondition(testCR.GetConditions(), constant.ConditionTypeClusterCABundleDistributed)
			Expect(bundleCond).NotTo(BeNil())
			Expect(bundleCond.Status).To(Equal(metav1.ConditionTrue))

			// Ready should be true (deployment ready)
			readyCond := apimeta.FindStatusCondition(testCR.GetConditions(), TypeReady)
			Expect(readyCond).NotTo(BeNil())
			Expect(readyCond.Status).To(Equal(metav1.ConditionTrue))
			Expect(readyCond.Message).To(Equal("All 1 deployments are ready"))
		})
	})

	Describe("UpdateComponentStatuses with WithAllowedUnavailableReplicas", func() {
		dexKey := client.ObjectKey{Namespace: "konflux-ui", Name: "dex"}
		dexAllowance := WithAllowedUnavailableReplicas(dexKey, 1)
		var (
			ui     *konfluxv1alpha1.KonfluxUI
			scheme *runtime.Scheme
		)

		BeforeEach(func() {
			scheme = runtime.NewScheme()
			Expect(appsv1.AddToScheme(scheme)).To(Succeed())
			Expect(konfluxv1alpha1.AddToScheme(scheme)).To(Succeed())
			ui = &konfluxv1alpha1.KonfluxUI{ObjectMeta: metav1.ObjectMeta{Name: "test-ui"}}
		})

		newDeployment := func(key client.ObjectKey, desired *int32, current, ready, updated int32) *appsv1.Deployment {
			return &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:      key.Name,
					Namespace: key.Namespace,
					Labels:    map[string]string{constant.KonfluxOwnerLabel: ui.Name},
				},
				Spec: appsv1.DeploymentSpec{Replicas: desired},
				Status: appsv1.DeploymentStatus{
					Replicas:        current,
					ReadyReplicas:   ready,
					UpdatedReplicas: updated,
				},
			}
		}

		DescribeTable("sets Deployment and overall readiness from the desired and ready replica counts",
			func(desired *int32, current, ready, updated int32, want metav1.ConditionStatus) {
				dex := newDeployment(dexKey, desired, current, ready, updated)
				cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(dex).Build()

				Expect(UpdateComponentStatuses(context.Background(), cl, ui, dexAllowance)).To(Succeed())
				Expect(apimeta.IsStatusConditionPresentAndEqual(ui.GetConditions(), dexKey.String(), want)).To(BeTrue())
				Expect(apimeta.IsStatusConditionPresentAndEqual(ui.GetConditions(), TypeReady, want)).To(BeTrue())
			},
			Entry("accepts three of three ready", ptr.To(int32(3)), int32(3), int32(3), int32(3), metav1.ConditionTrue),
			Entry("accepts two of three ready", ptr.To(int32(3)), int32(3), int32(2), int32(3), metav1.ConditionTrue),
			Entry("rejects one of three ready", ptr.To(int32(3)), int32(3), int32(1), int32(3), metav1.ConditionFalse),
			Entry("rejects zero of three ready", ptr.To(int32(3)), int32(3), int32(0), int32(3), metav1.ConditionFalse),
			Entry("accepts one of two ready", ptr.To(int32(2)), int32(2), int32(1), int32(2), metav1.ConditionTrue),
			Entry("accepts one of one ready", ptr.To(int32(1)), int32(1), int32(1), int32(1), metav1.ConditionTrue),
			Entry("rejects zero of one ready", ptr.To(int32(1)), int32(1), int32(0), int32(1), metav1.ConditionFalse),
			Entry("rejects zero desired even with a remaining ready replica", ptr.To(int32(0)), int32(1), int32(1), int32(1), metav1.ConditionFalse),
			Entry("counts ready replicas during a rollout", ptr.To(int32(3)), int32(3), int32(2), int32(1), metav1.ConditionTrue),
			Entry("defaults to one desired replica", nil, int32(1), int32(1), int32(1), metav1.ConditionTrue),
		)

		DescribeTable("evaluates readiness against configured replicas when fewer exist",
			func(current int32, wantReady metav1.ConditionStatus, wantReason, wantMessage string) {
				dex := newDeployment(dexKey, ptr.To(int32(3)), current, current, current)
				cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(dex).Build()

				Expect(UpdateComponentStatuses(context.Background(), cl, ui, dexAllowance)).To(Succeed())
				Expect(apimeta.IsStatusConditionPresentAndEqual(ui.GetConditions(), TypeReady, wantReady)).To(BeTrue())
				cond := apimeta.FindStatusCondition(ui.GetConditions(), dexKey.String())
				Expect(cond).NotTo(BeNil())
				Expect(cond.Status).To(Equal(wantReady))
				Expect(cond.Reason).To(Equal(wantReason))
				Expect(cond.Message).To(Equal(wantMessage))
			},
			Entry("one current and ready out of three configured", int32(1), metav1.ConditionFalse, ReasonDeploymentNotReady,
				"Ready: 1/3, Minimum ready: 2, Current: 1, Updated: 1"),
			Entry("two current and ready out of three configured", int32(2), metav1.ConditionTrue, ReasonDeploymentReady,
				"Ready: 2/3, Minimum ready: 2, Current: 2, Updated: 2"),
		)

		It("reports rollout diagnostics when Dex is below the readiness threshold", func() {
			dex := newDeployment(dexKey, ptr.To(int32(3)), 3, 1, 3)
			dex.Status.Conditions = []appsv1.DeploymentCondition{
				{
					Type:    appsv1.DeploymentProgressing,
					Status:  corev1.ConditionFalse,
					Reason:  "ProgressDeadlineExceeded",
					Message: "ReplicaSet did not progress",
				},
				{
					Type:    appsv1.DeploymentReplicaFailure,
					Status:  corev1.ConditionTrue,
					Reason:  "FailedCreate",
					Message: "Pod creation failed",
				},
			}
			const diagnostics = " - ProgressDeadlineExceeded: ReplicaSet did not progress - ReplicaFailure: Pod creation failed"
			cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(dex).Build()

			Expect(UpdateComponentStatuses(context.Background(), cl, ui)).To(Succeed())
			Expect(apimeta.IsStatusConditionFalse(ui.GetConditions(), TypeReady)).To(BeTrue())
			cond := apimeta.FindStatusCondition(ui.GetConditions(), dexKey.String())
			Expect(cond).NotTo(BeNil())
			Expect(cond.Message).To(Equal("Ready: 1/3, Updated: 3/3" + diagnostics))

			Expect(UpdateComponentStatuses(context.Background(), cl, ui, dexAllowance)).To(Succeed())
			Expect(apimeta.IsStatusConditionFalse(ui.GetConditions(), TypeReady)).To(BeTrue())
			cond = apimeta.FindStatusCondition(ui.GetConditions(), dexKey.String())
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Message).To(Equal("Ready: 1/3, Minimum ready: 2, Current: 3, Updated: 3" + diagnostics))
		})

		DescribeTable("requires other Deployments to meet the strict readiness check",
			func(otherKey client.ObjectKey) {
				dex := newDeployment(dexKey, ptr.To(int32(3)), 3, 2, 3)
				other := newDeployment(otherKey, ptr.To(int32(3)), 3, 2, 3)
				cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(dex, other).Build()

				Expect(UpdateComponentStatuses(context.Background(), cl, ui, dexAllowance)).To(Succeed())
				Expect(apimeta.IsStatusConditionTrue(ui.GetConditions(), dexKey.String())).To(BeTrue())
				Expect(apimeta.IsStatusConditionFalse(ui.GetConditions(), otherKey.String())).To(BeTrue())
				Expect(apimeta.IsStatusConditionFalse(ui.GetConditions(), TypeReady)).To(BeTrue())
			},
			Entry("an unready proxy", client.ObjectKey{Namespace: "konflux-ui", Name: "proxy"}),
			Entry("another Deployment named Dex", client.ObjectKey{Namespace: "other-namespace", Name: "dex"}),
		)
	})

	Describe("CronJobLastRunCondition", func() {
		earlier := metav1.NewTime(time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC))
		later := metav1.NewTime(time.Date(2026, 1, 1, 11, 0, 0, 0, time.UTC))

		DescribeTable("derives condition from CronJob status",
			func(status batchv1.CronJobStatus, wantStatus metav1.ConditionStatus, wantReason, wantMessage string) {
				cj := &batchv1.CronJob{
					ObjectMeta: metav1.ObjectMeta{Name: "segment-bridge", Namespace: "segment-bridge"},
					Status:     status,
				}
				cond := CronJobLastRunCondition(cj)
				Expect(cond.Type).To(Equal("cronjob-lastrun/segment-bridge.segment-bridge"))
				Expect(cond.Status).To(Equal(wantStatus))
				Expect(cond.Reason).To(Equal(wantReason))
				Expect(cond.Message).To(Equal(wantMessage))
			},
			Entry("never scheduled",
				batchv1.CronJobStatus{},
				metav1.ConditionUnknown, ReasonCronJobNeverRun, "CronJob has not been scheduled yet"),
			Entry("active run in progress",
				batchv1.CronJobStatus{LastScheduleTime: &later, LastSuccessfulTime: &earlier, Active: []corev1.ObjectReference{{Name: "job-1"}}},
				metav1.ConditionUnknown, ReasonCronJobRunning, "CronJob has an active run in progress"),
			Entry("last scheduled run succeeded (later timestamp)",
				batchv1.CronJobStatus{LastScheduleTime: &earlier, LastSuccessfulTime: &later},
				metav1.ConditionTrue, ReasonCronJobLastRunSucceeded, "Last scheduled run succeeded"),
			Entry("last scheduled run succeeded (equal timestamps)",
				batchv1.CronJobStatus{LastScheduleTime: &earlier, LastSuccessfulTime: &earlier},
				metav1.ConditionTrue, ReasonCronJobLastRunSucceeded, "Last scheduled run succeeded"),
			Entry("succeeded without LastScheduleTime",
				batchv1.CronJobStatus{LastSuccessfulTime: &earlier},
				metav1.ConditionTrue, ReasonCronJobLastRunSucceeded, "Last scheduled run succeeded"),
			Entry("scheduled run finished without success",
				batchv1.CronJobStatus{LastScheduleTime: &later, LastSuccessfulTime: &earlier},
				metav1.ConditionFalse, ReasonCronJobLastRunFailed, "Last scheduled run did not succeed"),
			Entry("scheduled run finished with no prior success",
				batchv1.CronJobStatus{LastScheduleTime: &earlier},
				metav1.ConditionFalse, ReasonCronJobLastRunFailed, "Last scheduled run did not succeed"),
		)

		It("preserves the condition via WithExtraConditions without affecting Ready", func() {
			scheme := runtime.NewScheme()
			Expect(appsv1.AddToScheme(scheme)).To(Succeed())
			Expect(konfluxv1alpha1.AddToScheme(scheme)).To(Succeed())

			sb := &konfluxv1alpha1.KonfluxSegmentBridge{
				ObjectMeta: metav1.ObjectMeta{Name: "konflux-segment-bridge", Generation: 1},
			}
			cj := &batchv1.CronJob{
				ObjectMeta: metav1.ObjectMeta{Name: "segment-bridge", Namespace: "segment-bridge"},
				Status:     batchv1.CronJobStatus{LastScheduleTime: &later, LastSuccessfulTime: &earlier},
			}
			cl := fake.NewClientBuilder().WithScheme(scheme).Build()

			Expect(UpdateComponentStatuses(context.Background(), cl, sb, WithExtraConditions(CronJobLastRunCondition(cj)))).To(Succeed())
			Expect(IsConditionTrue(sb, TypeReady)).To(BeTrue())
			lastRun := apimeta.FindStatusCondition(sb.GetConditions(), CronJobLastRunConditionType("segment-bridge", "segment-bridge"))
			Expect(lastRun).NotTo(BeNil())
			Expect(lastRun.Status).To(Equal(metav1.ConditionFalse))
			Expect(lastRun.Reason).To(Equal(ReasonCronJobLastRunFailed))
		})
	})
})
