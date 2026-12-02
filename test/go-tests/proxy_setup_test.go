package go_tests

import (
	"net/http"
	"testing"
)

func TestProxySecretsListExpectedStatus(t *testing.T) {
	tests := []struct {
		name     string
		prefix   string
		override string
		expected int
	}{
		{name: "default tenant", expected: http.StatusForbidden},
		{name: "prefixed default tenant", prefix: "e2e-", expected: http.StatusForbidden},
		{
			name:     "explicit prefixed default tenant",
			prefix:   "e2e-",
			override: "e2e-default-tenant",
			expected: http.StatusForbidden,
		},
		{
			name:     "prefixed alternate tenant",
			prefix:   "e2e-",
			override: "e2e-user-ns1",
			expected: http.StatusOK,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("KONFLUX_NAMESPACE_PREFIX", test.prefix)
			if test.override != "" {
				t.Setenv("KONFLUX_PROXY_TEST_NAMESPACE", test.override)
			}

			if got := proxySecretsListExpectedStatus(); got != test.expected {
				t.Errorf("expected status %d, got %d", test.expected, got)
			}
		})
	}
}
