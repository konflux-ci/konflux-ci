package go_tests

import (
	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
)

var proxyScheme = runtime.NewScheme()

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(proxyScheme))
	utilruntime.Must(konfluxv1alpha1.AddToScheme(proxyScheme))
}

// NewClient builds a controller-runtime client from KUBECONFIG or ~/.kube/config.
func NewClient() (crclient.Client, error) {
	cfg, err := config.GetConfig()
	if err != nil {
		return nil, err
	}
	return crclient.New(cfg, crclient.Options{Scheme: proxyScheme})
}
