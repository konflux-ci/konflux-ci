module github.com/konflux-ci/konflux-ci/test/go-tests

go 1.27.4

replace (
	github.com/antlr/antlr4 => github.com/antlr/antlr4 v0.0.0-20211106181442-e4c1a74c66bd
	github.com/apcera/gssapi => github.com/openshift/gssapi v0.0.0-20260819120910-d6b72669a11e
	github.com/docker/distribution => github.com/docker/distribution v2.8.3+incompatible
	github.com/docker/distribution/reference => github.com/distribution/reference v0.6.0
	github.com/docker/docker => github.com/docker/docker v28.5.2+incompatible
	github.com/konflux-ci/konflux-ci/operator => ../../operator
	k8s.io/api => k8s.io/api v0.38.0
	k8s.io/apiextensions-apiserver => k8s.io/apiextensions-apiserver v0.38.0
	k8s.io/apimachinery => k8s.io/apimachinery v0.38.0
	k8s.io/apiserver => k8s.io/apiserver v0.38.0
	k8s.io/cli-runtime => k8s.io/cli-runtime v0.38.0
	k8s.io/client-go => k8s.io/client-go v0.38.0
	k8s.io/cloud-provider => k8s.io/cloud-provider v0.38.0
	k8s.io/cluster-bootstrap => k8s.io/cluster-bootstrap v0.38.0
	k8s.io/code-generator => k8s.io/code-generator v0.38.0
	k8s.io/component-base => k8s.io/component-base v0.38.0
	k8s.io/component-helpers => k8s.io/component-helpers v0.38.0
	k8s.io/controller-manager => k8s.io/controller-manager v0.38.0
	k8s.io/cri-api => k8s.io/cri-api v0.38.0
	k8s.io/csi-translation-lib => k8s.io/csi-translation-lib v0.38.0
	k8s.io/kube-aggregator => k8s.io/kube-aggregator v0.38.0
	k8s.io/kube-controller-manager => k8s.io/kube-controller-manager v0.38.0
	k8s.io/kube-proxy => k8s.io/kube-proxy v0.38.0
	k8s.io/kube-scheduler => k8s.io/kube-scheduler v0.38.0
	k8s.io/kubectl => k8s.io/kubectl v0.38.0
	k8s.io/kubelet => k8s.io/kubelet v0.38.0
	k8s.io/metrics => k8s.io/metrics v0.38.0
	k8s.io/mount-utils => k8s.io/mount-utils v0.38.0
	k8s.io/pod-security-admission => k8s.io/pod-security-admission v0.38.0
	k8s.io/sample-apiserver => k8s.io/sample-apiserver v0.38.0
	sigs.k8s.io/controller-runtime => sigs.k8s.io/controller-runtime v0.25.3
	vbom.ml/util => github.com/fvbommel/util v0.0.3
)

require (
	github.com/coder/websocket v1.8.17
	github.com/codeready-toolchain/api v0.0.0-20261209080720-f53af52b6da4
	github.com/conforma/crds/api v0.1.53
	github.com/devfile/library/v2 v2.4.0
	github.com/gofri/go-github-ratelimit/v2 v2.0.2
	github.com/google/go-github/v94 v94.0.0
	github.com/h2non/gock v1.2.0
	github.com/konflux-ci/application-api v0.0.0-20261222151753-2df750800850
	github.com/konflux-ci/build-service v0.0.0-20261223171445-ae53946bdfd4
	github.com/konflux-ci/image-controller v0.0.0-20261221162818-da84fea10b90
	github.com/konflux-ci/integration-service v0.0.0-20261220041214-c95a321911cd
	github.com/konflux-ci/konflux-ci/operator v0.0.0
	github.com/konflux-ci/operator-toolkit v0.0.0-20261202190329-2acba9501825
	github.com/konflux-ci/release-service v0.0.0-20261223090019-da3529c8f4c6
	github.com/onsi/ginkgo/v2 v2.41.0
	github.com/onsi/gomega v1.47.6
	github.com/opencontainers/image-spec v1.1.1
	github.com/openshift-pipelines/pipelines-as-code v0.55.0
	github.com/openshift/api v0.0.0-20261222181903-40a487067b99
	github.com/openshift/client-go v0.0.0-20261218164314-e5b10d028de2
	github.com/openshift/library-go v0.0.0-20261222145646-e1d62f271d8e
	github.com/redhat-appstudio/jvm-build-service v0.0.0-20250301023318-b47170d413c5
	github.com/stretchr/testify v1.12.1
	github.com/tektoncd/pipeline v1.20.0
	golang.org/x/oauth2 v0.38.0
	k8s.io/api v0.38.0
	k8s.io/apimachinery v0.38.0
	k8s.io/client-go v11.0.0+incompatible
	k8s.io/klog/v2 v2.140.0
	k8s.io/utils v0.0.0-20261228143213-df350c747765
	knative.dev/pkg v0.0.0-20261220170905-5c420018d910
	oras.land/oras-go/v2 v2.7.1
	sigs.k8s.io/controller-runtime v0.25.3
	// Grouped with kubernetes/kueue manifests via renovate.json packageRules groupName "kueue".
	sigs.k8s.io/kueue v0.19.14
	sigs.k8s.io/yaml v1.6.0
)

require (
	cel.dev/cel-go v0.33.5 // indirect
	cel.dev/expr v0.26.0 // indirect
	codeberg.org/mvdkleijn/forgejo-sdk/forgejo/v3 v3.0.0 // indirect
	dario.cat/mergo v1.0.2 // indirect
	github.com/42wim/httpsig v1.3.0 // indirect
	github.com/Masterminds/semver/v3 v3.5.0 // indirect
	github.com/Microsoft/go-winio v0.6.4 // indirect
	github.com/ProtonMail/go-crypto v1.5.2 // indirect
	github.com/antlr4-go/antlr/v4 v4.13.1 // indirect
	github.com/beorn7/perks v1.0.1 // indirect
	github.com/blendle/zapdriver v1.3.1 // indirect
	github.com/bradleyfalzon/ghinstallation/v2 v2.19.0 // indirect
	github.com/cenkalti/backoff/v7 v7.0.3 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/cloudflare/circl v1.6.5 // indirect
	github.com/cyphar/filepath-securejoin v0.7.0 // indirect
	github.com/davecgh/go-spew v1.1.2-0.20180830191138-d8f796af33cc // indirect
	github.com/davidmz/go-pageant v1.1.0 // indirect
	github.com/docker/cli v29.10.2+incompatible // indirect
	github.com/docker/docker-credential-helpers v0.9.8 // indirect
	github.com/emirpasic/gods v1.18.1 // indirect
	github.com/evanphx/json-patch/v5 v5.9.11 // indirect
	github.com/fatih/color v1.19.0 // indirect
	github.com/fsnotify/fsnotify v1.10.1 // indirect
	github.com/fxamacker/cbor/v2 v2.10.0 // indirect
	github.com/go-fed/httpsig v1.1.1-0.20201223112313-55836744818e // indirect
	github.com/go-git/gcfg v1.5.1-0.20230307220236-3a3c6141e376 // indirect
	github.com/go-git/go-billy/v5 v5.9.2 // indirect
	github.com/go-git/go-git/v5 v5.19.5 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/go-openapi/errors v0.22.9 // indirect
	github.com/go-openapi/jsonpointer v1.0.4 // indirect
	github.com/go-openapi/jsonreference v1.0.3 // indirect
	github.com/go-openapi/strfmt v0.27.5 // indirect
	github.com/go-openapi/swag v0.29.3 // indirect
	github.com/go-openapi/swag/cmdutils v0.29.3 // indirect
	github.com/go-openapi/swag/conv v0.29.3 // indirect
	github.com/go-openapi/swag/fileutils v0.29.3 // indirect
	github.com/go-openapi/swag/jsonutils v0.29.3 // indirect
	github.com/go-openapi/swag/loading v0.29.3 // indirect
	github.com/go-openapi/swag/mangling v0.29.3 // indirect
	github.com/go-openapi/swag/netutils v0.29.3 // indirect
	github.com/go-openapi/swag/pools v0.29.3 // indirect
	github.com/go-openapi/swag/stringutils v0.29.3 // indirect
	github.com/go-openapi/swag/typeutils v0.29.3 // indirect
	github.com/go-openapi/swag/yamlutils v0.29.3 // indirect
	github.com/go-task/slim-sprig/v3 v3.0.0 // indirect
	github.com/go-viper/mapstructure/v2 v2.5.0 // indirect
	github.com/gobwas/glob v1.1.0 // indirect
	github.com/golang-jwt/jwt/v4 v4.5.2 // indirect
	github.com/golang/groupcache v0.0.0-20241129210726-2c02b8208cf8 // indirect
	github.com/google/btree v1.1.3 // indirect
	github.com/google/gnostic-models v0.7.3 // indirect
	github.com/google/go-cmp v0.7.0 // indirect
	github.com/google/go-containerregistry v0.22.1 // indirect
	github.com/google/go-github/v45 v45.2.0 // indirect
	github.com/google/go-github/v88 v88.0.0 // indirect
	github.com/google/go-querystring v1.2.0 // indirect
	github.com/google/gofuzz v1.2.1-0.20221018181003-5dfa3b7056d4 // indirect
	github.com/google/pprof v0.0.0-20261226191747-6a9d7e0fa8d5 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/gorilla/websocket v1.5.4-0.20250319132907-e064f32e3674 // indirect
	github.com/gregjones/httpcache v0.0.0-20190611155906-901d90724c79 // indirect
	github.com/grpc-ecosystem/grpc-gateway/v2 v2.34.0 // indirect
	github.com/h2non/parth v0.0.0-20190131123155-b4df798d6542 // indirect
	github.com/hashicorp/errwrap v1.1.0 // indirect
	github.com/hashicorp/go-cleanhttp v0.5.2 // indirect
	github.com/hashicorp/go-multierror v1.1.1 // indirect
	github.com/hashicorp/go-retryablehttp v0.7.8 // indirect
	github.com/hashicorp/go-version v1.9.0 // indirect
	github.com/hashicorp/golang-lru v1.0.2 // indirect
	github.com/jbenet/go-context v0.0.0-20150711004518-d14ea06fba99 // indirect
	github.com/json-iterator/go v1.1.12 // indirect
	github.com/kelseyhightower/envconfig v1.4.0 // indirect
	github.com/kevinburke/ssh_config v1.6.0 // indirect
	github.com/klauspost/compress v1.20.2 // indirect
	github.com/mattn/go-colorable v0.1.16 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/moby/spdystream v0.5.1 // indirect
	github.com/modern-go/concurrent v0.0.0-20180306012644-bacd9c7ef1dd // indirect
	github.com/modern-go/reflect2 v1.0.3-0.20250322232337-35a7c28c31ee // indirect
	github.com/munnerz/goautoneg v0.0.0-20191010083416-a7dc8b61c822 // indirect
	github.com/oklog/ulid/v2 v2.1.2 // indirect
	github.com/opencontainers/go-digest v1.0.0 // indirect
	github.com/operator-framework/operator-lib v0.19.0 // indirect
	github.com/pandatix/go-abnf v0.5.5 // indirect
	github.com/peterbourgon/diskv v2.0.1+incompatible // indirect
	github.com/pjbgf/sha1cd v0.8.0 // indirect
	github.com/pkg/errors v0.9.1 // indirect
	github.com/pmezard/go-difflib v1.0.1-0.20181226105442-5d4384ee4fb2 // indirect
	github.com/prometheus/client_golang v1.25.0 // indirect
	github.com/prometheus/client_model v0.6.3 // indirect
	github.com/prometheus/common v0.74.0 // indirect
	github.com/prometheus/otlptranslator v1.0.0 // indirect
	github.com/prometheus/procfs v0.23.0 // indirect
	github.com/santhosh-tekuri/jsonschema/v5 v5.3.1 // indirect
	github.com/sergi/go-diff v1.4.5 // indirect
	github.com/sirupsen/logrus v1.10.2 // indirect
	github.com/skeema/knownhosts v1.3.3 // indirect
	github.com/spf13/afero v1.15.0 // indirect
	github.com/spf13/pflag v1.1.0 // indirect
	github.com/x448/float16 v0.8.4 // indirect
	github.com/xanzy/go-gitlab v0.108.0 // indirect
	github.com/xanzy/ssh-agent v0.3.3 // indirect
	go.opentelemetry.io/auto/sdk v1.2.2 // indirect
	go.opentelemetry.io/otel v1.48.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc v1.48.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp v1.48.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlptrace v1.48.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc v1.48.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp v1.48.0 // indirect
	go.opentelemetry.io/otel/exporters/prometheus v0.70.0 // indirect
	go.opentelemetry.io/otel/exporters/stdout/stdouttrace v1.48.0 // indirect
	go.opentelemetry.io/otel/log v1.48.0 // indirect
	go.opentelemetry.io/otel/metric v1.48.0 // indirect
	go.opentelemetry.io/otel/sdk v1.48.0 // indirect
	go.opentelemetry.io/otel/sdk/metric v1.48.0 // indirect
	go.opentelemetry.io/otel/trace v1.48.0 // indirect
	go.opentelemetry.io/proto/otlp v1.12.0 // indirect
	go.opentelemetry.io/proto/slim/otlp v1.11.1 // indirect
	go.uber.org/multierr v1.11.0 // indirect
	go.uber.org/zap v1.28.0 // indirect
	go.yaml.in/yaml/v2 v2.4.5 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/crypto v0.62.0 // indirect
	golang.org/x/crypto/openpgp v0.1.0-deprecated // indirect
	golang.org/x/exp v0.0.0-20261206190424-7640f1e0f9bf // indirect
	golang.org/x/mod v0.44.0 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/term v0.49.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	golang.org/x/time v0.16.0 // indirect
	golang.org/x/tools v0.54.0 // indirect
	gomodules.xyz/jsonpatch/v2 v2.5.0 // indirect
	google.golang.org/genproto/googleapis/api v0.0.0-20261208174415-ec42e8b014cb // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261208174415-ec42e8b014cb // indirect
	google.golang.org/grpc v1.86.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
	gopkg.in/evanphx/json-patch.v4 v4.13.0 // indirect
	gopkg.in/inf.v0 v0.9.1 // indirect
	gopkg.in/warnings.v0 v0.1.2 // indirect
	k8s.io/apiextensions-api v0.38.0 // indirect
	k8s.io/apiextensions-apiserver v0.38.0 // indirect
	k8s.io/klog v1.0.0 // indirect
	k8s.io/kube-openapi v0.0.0-20261014044854-ca3452a79603 // indirect
	k8s.io/streaming v0.38.0 // indirect
	sigs.k8s.io/json v0.0.0-20260909141634-11ed52e25bc5 // indirect
	sigs.k8s.io/randfill v1.0.0 // indirect
	sigs.k8s.io/structured-merge-diff/v6 v6.4.2 // indirect
	sigs.k8s.io/structured-merge-diff/v7 v7.0.1 // indirect
)

replace github.com/expr-lang/expr => github.com/expr-lang/expr v1.18.2

replace github.com/go-chi/chi/v5 => github.com/go-chi/chi/v5 v5.5.0

replace github.com/go-chi/chi => github.com/go-chi/chi/v5 v5.5.0
