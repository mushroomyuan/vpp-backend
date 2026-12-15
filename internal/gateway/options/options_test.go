package options

import (
	"strings"
	"testing"
	"time"
)

func TestValidateMappingReconcile(t *testing.T) {
	cases := []struct {
		name      string
		configure func(*Options)
		wantErr   string
	}{
		{
			name:      "defaults are valid",
			configure: func(*Options) {},
		},
		{
			name:      "zero interval rejected",
			configure: func(o *Options) { o.MappingReconcile.Interval = 0 },
			wantErr:   "mapping-reconcile.interval",
		},
		{
			name:      "zero batch rejected",
			configure: func(o *Options) { o.MappingReconcile.BatchSize = 0 },
			wantErr:   "mapping-reconcile.batch-size",
		},
		{
			name:      "explicit values accepted",
			configure: func(o *Options) { o.MappingReconcile.Interval = time.Minute; o.MappingReconcile.BatchSize = 1 },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("APP_ENV", "dev")
			opts := NewOptions()
			tc.configure(opts)

			joined := ""
			for _, err := range opts.Validate() {
				joined += err.Error() + "\n"
			}
			if tc.wantErr == "" {
				if strings.Contains(joined, "mapping-reconcile") {
					t.Fatalf("unexpected error: %s", joined)
				}
				return
			}
			if !strings.Contains(joined, tc.wantErr) {
				t.Fatalf("expected %q, got %s", tc.wantErr, joined)
			}
		})
	}
}
