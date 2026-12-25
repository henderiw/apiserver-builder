package builder

import (
	"io"
	"testing"

	"github.com/henderiw/apiserver-builder/pkg/cmd/apiserverbuilder/options"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// isolateOptions clears the package-level option hooks for one test and restores
// them afterwards. Tests using it must not run in parallel.
func isolateOptions(t *testing.T) {
	t.Helper()
	serverFns, flagFns, debug := options.ServerOptionsFns, options.FlagsFns, enablesLocalStandaloneDebugging
	options.ServerOptionsFns, options.FlagsFns, enablesLocalStandaloneDebugging = nil, nil, false
	t.Cleanup(func() {
		options.ServerOptionsFns, options.FlagsFns, enablesLocalStandaloneDebugging = serverFns, flagFns, debug
	})
}

// completeOptions parses args and completes the options the way the server command does.
func completeOptions(t *testing.T, args ...string) *ServerOptions {
	t.Helper()
	o := options.NewServerOptions(io.Discard, io.Discard)
	fs := pflag.NewFlagSet(t.Name(), pflag.ContinueOnError)
	o.RecommendedOptions.AddFlags(fs)
	options.ApplyFlagsFns(fs)
	require.NoError(t, fs.Parse(args))
	require.NoError(t, o.Complete())
	return o
}

func TestEtcdServersRequiredByDefault(t *testing.T) {
	isolateOptions(t)
	o := completeOptions(t)
	require.ErrorContains(t, o.Validate(nil), "--etcd-servers must be specified")
}

func TestWithoutEtcd(t *testing.T) {
	isolateOptions(t)
	NewAPIServer().WithoutEtcd()

	o := completeOptions(t)
	assert.Nil(t, o.RecommendedOptions.Etcd)
	require.NoError(t, o.Validate(nil))
}

func TestStandaloneDebugMode(t *testing.T) {
	tests := map[string]struct {
		args              []string
		wantErr           bool
		wantAuthorization bool
	}{
		"disabled": {
			wantAuthorization: true,
		},
		"disabled on any address": {
			args:              []string{"--bind-address=0.0.0.0"},
			wantAuthorization: true,
		},
		"enabled on localhost": {
			args: []string{"--standalone-debug-mode", "--bind-address=127.0.0.1"},
		},
		"enabled on the default address": {
			args:              []string{"--standalone-debug-mode"},
			wantErr:           true,
			wantAuthorization: true,
		},
		"enabled on another address": {
			args:              []string{"--standalone-debug-mode", "--bind-address=192.0.2.1"},
			wantErr:           true,
			wantAuthorization: true,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			isolateOptions(t)
			NewAPIServer().WithoutEtcd().WithLocalDebugExtension()

			o := completeOptions(t, tc.args...)
			err := o.Validate(nil)
			if tc.wantErr {
				require.ErrorContains(t, err, "--bind-address must be")
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.wantAuthorization, o.RecommendedOptions.Authorization != nil,
				"authorization enabled")
		})
	}
}
