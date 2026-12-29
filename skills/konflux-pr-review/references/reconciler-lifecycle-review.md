# Reconciler Lifecycle Review

Use this reference for changes to controllers, reconcilers, synchronizers,
Kubernetes object copying or mirroring, and their RBAC. Review the feature as a
desired-state lifecycle, not only as a collection of changed hunks.

## Lifecycle matrix

Trace each managed object through the applicable cases below. Record a finding
when the desired state is not reached, a stale grant or object remains, or the
run reports success despite failing to reconcile.

| Dimension | Cases to examine |
|-----------|------------------|
| Source lifecycle | created, changed, becomes ineligible, deleted, deleted and recreated under the same name |
| Destination state | absent, correct, drifted, terminating, unmanaged, owned by another source |
| Dependencies | present, missing from the snapshot, failed to reconcile, installed out of band |
| Failure behavior | one object fails, later independent objects, dependent objects, aggregate run result |
| Exposure ordering | prerequisites versus queues, readiness, dispatch, or other feature exposure |

Selection and garbage collection are one contract. For every predicate that
makes an object eligible, check what happens when the source object still
exists but stops satisfying that predicate. Direct source existence is not
proof that a conditionally selected destination object remains desired.

When a source is recreated under the same name, distinguish immutable fields
that require replacement from mutable fields that can be updated in place.
Check for unnecessary UID churn and a missing-object window. Preserve fields
owned or populated by the destination API server.

Apply the same immutability check to drift correction. When a managed object
has drifted and the reconciler corrects it via Patch or Update, verify that no
field in the correction payload is immutable after creation in the K8s API. A
common pitfall: a spec-equality function correctly detects drift in an
immutable field, but the correction path includes that field in a patch, which
the API server rejects at runtime. The correction must delete and recreate the
object for the immutable portion. Fake clients do not enforce immutability —
this drift-correction path requires an envtest or real API server test that
proves the immutable-field case converges.

## Claims and selection predicates

Turn exclusion claims in the PR body, documentation, and comments into
counterexamples. Words such as "only", "never", "excluded", and "stays on the
hub" require negative cases, not only a positive fixture.

For RoleBinding or identity selection, consider empty subjects, users, groups,
mixed subject kinds, the default ServiceAccount, cross-namespace
ServiceAccounts, a missing ServiceAccount, and a missing Role or ClusterRole.
Verify that the implementation either rejects the whole binding or defines and
tests safe partial behavior. Check that names are not used without validating
kind, namespace, and the referenced object.

## Dependency and readiness ordering

Build the dependency graph for resources the change creates or copies. Verify
that dependencies are validated before dependents are created and before a
queue, Ready condition, dispatcher, admission path, or workload can expose the
feature to users.

Separately listed resources are not an atomic snapshot. Check the behavior
when a binding is observed before its subject or referenced role. A missing
dependency should produce a deliberate wait or failure and should not expose a
partially functional configuration. Preinstalled or bootstrap-provided
dependencies need an explicit preflight when their absence would otherwise
create ineffective objects and defer the failure to a workload.

## Client operations and deployed RBAC

Inventory every changed Kubernetes client operation and compare it with the
RBAC actually deployed for that identity:

| Code operation | Required authorization |
|----------------|------------------------|
| `Get`, `List`, `Watch` | matching read verb on the exact API group/resource and scope |
| `Create` | `create`; creating RBAC grants may also require `bind` or `escalate` |
| `Update` | `update` -- `patch` does not authorize it |
| `Patch` | `patch` -- `update` does not authorize it |
| `Delete`, `DeleteAllOf` | matching delete verb and intended namespace or cluster scope |

Check `resourceNames` restrictions and whether a ClusterRoleBinding turns
namespaced writes into cluster-wide authority. Treat permissions held only so
the synchronizer can manufacture another principal's permissions as an
escalation signal: prefer binding a preinstalled, narrowly scoped role when
possible. Evaluate what a stolen credential could do directly, including
choosing another ServiceAccount for a created workload and reading pod logs.

Fake clients and ordinary unit tests do not enforce Kubernetes authorization,
admission, immutability, defaulting, or server-populated fields. When behavior
depends on those properties, require an envtest, Kind, or equivalent real API
server test. For RBAC, map client operations to permissions and use
SubjectAccessReview or `kubectl auth can-i` assertions for both allowed and
forbidden operations.

## Error semantics and partial convergence

Classify each non-success path as a retryable failure, permanent conflict,
deliberate wait, safe skip, or success. Logging and returning `nil` is a
finding when required desired state was not reached or a workload can observe
the unresolved state.

For batch reconciliation, determine whether one invalid or unauthorized object
prevents independent objects later in the run from converging. Prefer
continuing independent work and returning an aggregate error when that matches
the component's retry model. Do not reconcile a dependent object after its
dependency failed. Tests should prove both partial convergence and a non-nil,
actionable overall error.

## Evidence required before approval

Do not approve based on test count or broad happy-path coverage. Before
approval, the review must have evidence for every applicable item:

- each changed client operation matches deployed RBAC;
- each selection predicate has a deselection and garbage-collection case;
- creation, drift, deletion, recreation, ownership conflict, and partial
  failure have been assessed;
- exclusion claims have adversarial counterexamples;
- dependencies and feature-exposure ordering are safe;
- authorization-sensitive behavior is tested against a real API server.

If an applicable item cannot be established from code or tests, report the
specific uncertainty as a test gap or concern instead of inferring safety.
