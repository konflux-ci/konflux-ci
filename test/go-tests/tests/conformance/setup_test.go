package conformance

import (
	"testing"

	"github.com/onsi/gomega"
)

func TestKonfluxCLINamespace(t *testing.T) {
	tests := []struct {
		name   string
		prefix string
		want   string
	}{
		{name: "without prefix", prefix: "", want: "konflux-cli"},
		{name: "with prefix", prefix: "e2e-", want: "e2e-konflux-cli"},
		{name: "trims surrounding whitespace", prefix: " e2e- ", want: "e2e-konflux-cli"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			t.Setenv("KONFLUX_NAMESPACE_PREFIX", tt.prefix)
			g.Expect(konfluxCLINamespace()).To(gomega.Equal(tt.want),
				"konfluxCLINamespace() with prefix %q", tt.prefix)
		})
	}
}
