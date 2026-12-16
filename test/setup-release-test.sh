#!/bin/bash
set -euo pipefail

repo_root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
real_kustomize=$(command -v "${KUSTOMIZE:-kustomize}")
fixture=$(mktemp -d)
trap 'rm -r "$fixture"' EXIT
mkdir "$fixture/bin"

cat > "$fixture/kustomization.yaml" <<'EOF'
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - admission.yaml
EOF

cat > "$fixture/bin/kubectl" <<'EOF'
#!/bin/bash
set -euo pipefail

case "$1 $2" in
    'api-resources --api-group=config.openshift.io'|'get secret') ;;
    'get enterprisecontractpolicy') printf '%s' '{}' ;;
    'get imagerepository')
        case "$7" in
            'jsonpath={.status.state}') printf '%s' ready ;;
            'jsonpath={.status.credentials.push-secret}') printf '%s' fixture-push ;;
            'jsonpath={.status.image.url}') printf '%s' quay.example/team/fixture ;;
            *) exit 2 ;;
        esac
        ;;
    'apply -f')
        manifest=$(cat)
        case "$manifest" in
            *'kind: ReleasePlanAdmission'*)
                printf '%s\n' "$manifest" > "$FIXTURE/admission.yaml"
                "$REAL_KUSTOMIZE" build "$FIXTURE" > "$FIXTURE/rendered.yaml"
                ;;
        esac
        ;;
    *) exit 2 ;;
esac
EOF
chmod +x "$fixture/bin/kubectl"

run_setup() {
    env -i PATH="$fixture/bin:/usr/bin:/bin" FIXTURE="$fixture" REAL_KUSTOMIZE="$real_kustomize" \
        bash "$repo_root/operator/upstream-kustomizations/cli/setup-release.sh" -I fixture -c client "$@"
}

run_setup -p "O'Reilly's SDK" -v "Vendor's Preview"
grep -Fx "      product_name: O'Reilly's SDK" "$fixture/rendered.yaml"
grep -Fx "      product_version: Vendor's Preview" "$fixture/rendered.yaml"

run_setup -p ''
grep -Fx '      product_name: sample-component' "$fixture/rendered.yaml"
