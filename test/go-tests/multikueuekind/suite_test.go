package multikueuekind

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestMultikueueKind(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "MultiKueue Kind Smoke Suite")
}
