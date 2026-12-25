// Package smoke starts a complete server built with apiserver-builder, backed by
// in-memory storage, and drives it through a real client. It needs neither etcd nor
// a cluster, and is meant to catch regressions when the k8s.io modules are upgraded.
//
// The builder keeps its scheme, APIs and options in package globals, so this package
// runs a single server for all tests.
package smoke

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/henderiw/apiserver-builder/pkg/builder"
	builderrest "github.com/henderiw/apiserver-builder/pkg/builder/rest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/watch"
	genericregistry "k8s.io/apiserver/pkg/registry/generic"
	"k8s.io/apiserver/pkg/registry/rest"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	restclient "k8s.io/client-go/rest"
)

const testTimeout = 30 * time.Second

var clientConfig *restclient.Config

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, "smoke server:", err)
		return 1
	}

	certDir, err := os.MkdirTemp("", "apiserver-builder-smoke")
	if err != nil {
		return fail(err)
	}
	defer os.RemoveAll(certDir)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fail(err)
	}
	clientConfig = &restclient.Config{
		Host:            "https://" + listener.Addr().String(),
		TLSClientConfig: restclient.TLSClientConfig{Insecure: true},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := newWidgetStore()
	cmd, err := builder.NewAPIServer().
		WithServerName("smoke").
		WithOpenAPIDefinitions("Smoke", "v1", widgetDefinitions).
		WithResourceAndHandler(&Widget{}, &builderrest.StorageProvider{
			ResourceStorageProviderFn: func(*runtime.Scheme, genericregistry.RESTOptionsGetter) (rest.Storage, error) {
				return store, nil
			},
		}).
		WithoutEtcd().
		WithLocalDebugExtension().
		WithOptionsFns(func(o *builder.ServerOptions) *builder.ServerOptions {
			o.RecommendedOptions.SecureServing.Listener = listener
			return o
		}).
		Build(ctx)
	if err != nil {
		return fail(err)
	}
	cmd.SilenceUsage = true
	cmd.SetArgs([]string{
		"--standalone-debug-mode",
		"--bind-address=127.0.0.1",
		"--enable-priority-and-fairness=false",
		"--cert-dir=" + certDir,
	})

	stopped := make(chan error, 1)
	go func() { stopped <- cmd.Execute() }()

	if err := waitReady(ctx, stopped); err != nil {
		return fail(err)
	}

	code := m.Run()

	cancel()
	select {
	case err := <-stopped:
		if err != nil {
			return fail(fmt.Errorf("shutdown: %w", err))
		}
	case <-time.After(testTimeout):
		return fail(fmt.Errorf("server did not stop within %s", testTimeout))
	}
	return code
}

func waitReady(ctx context.Context, stopped <-chan error) error {
	client, err := discovery.NewDiscoveryClientForConfig(clientConfig)
	if err != nil {
		return err
	}
	var last error
	err = wait.PollUntilContextTimeout(ctx, 100*time.Millisecond, testTimeout, true, func(ctx context.Context) (bool, error) {
		select {
		case err := <-stopped:
			return false, fmt.Errorf("server exited before it was ready: %w", err)
		default:
		}
		last = client.RESTClient().Get().AbsPath("/readyz").Do(ctx).Error()
		return last == nil, nil
	})
	if err != nil {
		return fmt.Errorf("%w (last readyz error: %v)", err, last)
	}
	return nil
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	t.Cleanup(cancel)
	return ctx
}

func widgets(t *testing.T, namespace string) dynamic.ResourceInterface {
	t.Helper()
	client, err := dynamic.NewForConfig(clientConfig)
	require.NoError(t, err)
	return client.Resource(widgetGVR).Namespace(namespace)
}

func newWidget(name string, spec map[string]any) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": name},
		"spec":     spec,
	}}
	obj.SetGroupVersionKind(widgetGVK)
	return obj
}

func color(t *testing.T, obj *unstructured.Unstructured) string {
	t.Helper()
	value, _, err := unstructured.NestedString(obj.Object, "spec", "color")
	require.NoError(t, err)
	return value
}

func names(list *unstructured.UnstructuredList) []string {
	out := []string{}
	for _, item := range list.Items {
		out = append(out, item.GetNamespace()+"/"+item.GetName())
	}
	return out
}

func TestDiscovery(t *testing.T) {
	client, err := discovery.NewDiscoveryClientForConfig(clientConfig)
	require.NoError(t, err)
	resources, err := client.ServerResourcesForGroupVersion(widgetGVR.GroupVersion().String())
	require.NoError(t, err)
	require.Len(t, resources.APIResources, 1)

	got := resources.APIResources[0]
	assert.Equal(t, "widgets", got.Name)
	assert.Equal(t, "Widget", got.Kind)
	assert.True(t, got.Namespaced)
	assert.ElementsMatch(t, []string{"create", "delete", "get", "list", "patch", "update", "watch"}, []string(got.Verbs))
}

func TestCRUD(t *testing.T) {
	ctx := testContext(t)
	client := widgets(t, "crud")

	created, err := client.Create(ctx, newWidget("one", map[string]any{"color": "red"}), metav1.CreateOptions{})
	require.NoError(t, err)
	assert.NotEmpty(t, created.GetUID())
	assert.NotEmpty(t, created.GetResourceVersion())
	assert.Equal(t, widgetGVK, created.GroupVersionKind())

	_, err = client.Create(ctx, newWidget("one", nil), metav1.CreateOptions{})
	assert.True(t, apierrors.IsAlreadyExists(err), "got %v", err)

	got, err := client.Get(ctx, "one", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "red", color(t, got))

	require.NoError(t, unstructured.SetNestedField(got.Object, "blue", "spec", "color"))
	updated, err := client.Update(ctx, got, metav1.UpdateOptions{})
	require.NoError(t, err)
	assert.Equal(t, "blue", color(t, updated))

	// got still has the old resourceVersion
	_, err = client.Update(ctx, got, metav1.UpdateOptions{})
	assert.True(t, apierrors.IsConflict(err), "got %v", err)

	require.NoError(t, client.Delete(ctx, "one", metav1.DeleteOptions{}))
	_, err = client.Get(ctx, "one", metav1.GetOptions{})
	assert.True(t, apierrors.IsNotFound(err), "got %v", err)
}

func TestListFieldSelectors(t *testing.T) {
	ctx := testContext(t)
	for _, ns := range []string{"list-a", "list-b"} {
		for _, name := range []string{"list-foo", "list-bar"} {
			_, err := widgets(t, ns).Create(ctx, newWidget(name, nil), metav1.CreateOptions{})
			require.NoError(t, err)
		}
	}

	tests := map[string]struct {
		namespace string
		selector  string
		want      []string
	}{
		"namespace":                {"list-a", "", []string{"list-a/list-foo", "list-a/list-bar"}},
		"name in namespace":        {"list-a", "metadata.name=list-foo", []string{"list-a/list-foo"}},
		"name in all namespaces":   {"", "metadata.name=list-foo", []string{"list-a/list-foo", "list-b/list-foo"}},
		"namespace selector":       {"", "metadata.namespace=list-b", []string{"list-b/list-foo", "list-b/list-bar"}},
		"name and namespace":       {"", "metadata.name=list-foo,metadata.namespace=list-b", []string{"list-b/list-foo"}},
		"contradicting namespaces": {"list-a", "metadata.namespace=list-b", []string{}},
		"name that does not exist": {"list-a", "metadata.name=nope", []string{}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			list, err := widgets(t, tc.namespace).List(ctx, metav1.ListOptions{FieldSelector: tc.selector})
			require.NoError(t, err)
			assert.ElementsMatch(t, tc.want, names(list))
		})
	}
}

func TestWatch(t *testing.T) {
	ctx := testContext(t)
	client := widgets(t, "watch")

	w, err := client.Watch(ctx, metav1.ListOptions{FieldSelector: "metadata.name=watched"})
	require.NoError(t, err)
	defer w.Stop()

	_, err = client.Create(ctx, newWidget("ignored", nil), metav1.CreateOptions{})
	require.NoError(t, err)
	obj, err := client.Create(ctx, newWidget("watched", map[string]any{"color": "red"}), metav1.CreateOptions{})
	require.NoError(t, err)
	require.NoError(t, unstructured.SetNestedField(obj.Object, "blue", "spec", "color"))
	_, err = client.Update(ctx, obj, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.NoError(t, client.Delete(ctx, "watched", metav1.DeleteOptions{}))

	for _, want := range []watch.EventType{watch.Added, watch.Modified, watch.Deleted} {
		select {
		case event, ok := <-w.ResultChan():
			require.True(t, ok, "watch closed while waiting for %s", want)
			require.Equal(t, want, event.Type)
			assert.Equal(t, "watched", event.Object.(*unstructured.Unstructured).GetName())
		case <-ctx.Done():
			t.Fatalf("timeout waiting for %s", want)
		}
	}
}

func TestServerSideApply(t *testing.T) {
	ctx := testContext(t)
	client := widgets(t, "ssa")

	// create through apply
	obj, err := client.Apply(ctx, "one", newWidget("one", map[string]any{"color": "red"}), metav1.ApplyOptions{FieldManager: "alice"})
	require.NoError(t, err)
	assert.Equal(t, "red", color(t, obj))
	require.Len(t, obj.GetManagedFields(), 1)
	assert.Equal(t, "alice", obj.GetManagedFields()[0].Manager)
	assert.Equal(t, metav1.ManagedFieldsOperationApply, obj.GetManagedFields()[0].Operation)

	// another manager can own another field
	obj, err = client.Apply(ctx, "one", newWidget("one", map[string]any{"size": int64(3)}), metav1.ApplyOptions{FieldManager: "bob"})
	require.NoError(t, err)
	assert.Equal(t, "red", color(t, obj))
	assert.Len(t, obj.GetManagedFields(), 2)

	// but not take over a field without force
	_, err = client.Apply(ctx, "one", newWidget("one", map[string]any{"color": "blue"}), metav1.ApplyOptions{FieldManager: "bob"})
	require.True(t, apierrors.IsConflict(err), "got %v", err)

	obj, err = client.Apply(ctx, "one", newWidget("one", map[string]any{"color": "blue"}), metav1.ApplyOptions{FieldManager: "bob", Force: true})
	require.NoError(t, err)
	assert.Equal(t, "blue", color(t, obj))

	// bob no longer applies size, so it is removed
	_, found, err := unstructured.NestedInt64(obj.Object, "spec", "size")
	require.NoError(t, err)
	assert.False(t, found, "size must be removed when its only owner stops applying it")
}

func TestOpenAPI(t *testing.T) {
	tests := map[string]struct {
		path      string
		refPrefix string
		schemas   []string
	}{
		"v2": {"/openapi/v2", "#/definitions/", []string{"definitions"}},
		"v3": {"/openapi/v3/apis/" + widgetGVR.GroupVersion().String(), "#/components/schemas/", []string{"components", "schemas"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			client, err := discovery.NewDiscoveryClientForConfig(clientConfig)
			require.NoError(t, err)
			raw, err := client.RESTClient().Get().AbsPath(tc.path).SetHeader("Accept", "application/json").Do(testContext(t)).Raw()
			require.NoError(t, err)

			var doc map[string]any
			require.NoError(t, json.Unmarshal(raw, &doc))
			schemas, found, err := unstructured.NestedMap(doc, tc.schemas...)
			require.NoError(t, err)
			require.True(t, found, "no schemas in %s", tc.path)

			// Names must not need JSON-pointer escaping: the SSA type converter
			// looks them up without unescaping.
			for schemaName := range schemas {
				assert.NotContains(t, schemaName, "/")
				assert.NotContains(t, schemaName, "~")
			}

			refs := collectRefs(doc)
			require.NotEmpty(t, refs)
			for ref := range refs {
				assert.NotContains(t, ref, "~")
				target, ok := strings.CutPrefix(ref, tc.refPrefix)
				if assert.True(t, ok, "unexpected $ref %q", ref) {
					assert.Contains(t, schemas, target, "$ref %q does not resolve", ref)
				}
			}

			assert.True(t, hasGVK(schemas, "Widget"), "no schema with the GVK extension for Widget")
			assert.True(t, hasGVK(schemas, "WidgetList"), "no schema with the GVK extension for WidgetList")
		})
	}
}

// collectRefs returns every $ref in an OpenAPI document that points to a schema.
func collectRefs(node any) map[string]struct{} {
	refs := map[string]struct{}{}
	var walk func(any)
	walk = func(node any) {
		switch n := node.(type) {
		case map[string]any:
			// v2 documents also share parameters through $ref
			if ref, ok := n["$ref"].(string); ok && !strings.HasPrefix(ref, "#/parameters/") {
				refs[ref] = struct{}{}
			}
			for _, child := range n {
				walk(child)
			}
		case []any:
			for _, child := range n {
				walk(child)
			}
		}
	}
	walk(node)
	return refs
}

func hasGVK(schemas map[string]any, kind string) bool {
	for _, s := range schemas {
		gvks, _, _ := unstructured.NestedSlice(s.(map[string]any), "x-kubernetes-group-version-kind")
		for _, gvk := range gvks {
			m, ok := gvk.(map[string]any)
			if ok && m["group"] == widgetGVR.Group && m["version"] == widgetGVR.Version && m["kind"] == kind {
				return true
			}
		}
	}
	return false
}
