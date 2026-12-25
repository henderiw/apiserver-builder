package utils

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
)

func newObject(namespace, name string) *metav1.PartialObjectMetadata {
	return &metav1.PartialObjectMetadata{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
	}
}

func TestParseFieldSelectorSelectsObjects(t *testing.T) {
	inNamespace := func(ns string) context.Context {
		return genericapirequest.WithNamespace(context.Background(), ns)
	}
	objects := []*metav1.PartialObjectMetadata{
		newObject("a", "foo"),
		newObject("a", "bar"),
		newObject("b", "foo"),
		newObject("b", "bar"),
	}
	all := []string{"a/foo", "a/bar", "b/foo", "b/bar"}

	tests := map[string]struct {
		ctx      context.Context
		selector fields.Selector
		want     []string
	}{
		"nil selector, no namespace in context": {
			ctx: context.Background(), want: all,
		},
		"empty selector, no namespace in context": {
			ctx: context.Background(), selector: fields.Everything(), want: all,
		},
		"nil selector, all namespaces": {
			ctx: inNamespace(""), want: all,
		},
		"nil selector, one namespace": {
			ctx: inNamespace("a"), want: []string{"a/foo", "a/bar"},
		},
		"empty selector, one namespace": {
			ctx: inNamespace("a"), selector: fields.Everything(), want: []string{"a/foo", "a/bar"},
		},
		"name, all namespaces": {
			ctx: inNamespace(""), selector: fields.ParseSelectorOrDie("metadata.name=foo"),
			want: []string{"a/foo", "b/foo"},
		},
		"name, one namespace": {
			ctx: inNamespace("a"), selector: fields.ParseSelectorOrDie("metadata.name=foo"),
			want: []string{"a/foo"},
		},
		"double equals": {
			ctx: inNamespace("a"), selector: fields.ParseSelectorOrDie("metadata.name==foo"),
			want: []string{"a/foo"},
		},
		"namespace, all namespaces": {
			ctx: inNamespace(""), selector: fields.ParseSelectorOrDie("metadata.namespace=b"),
			want: []string{"b/foo", "b/bar"},
		},
		"name then namespace": {
			ctx: inNamespace(""), selector: fields.ParseSelectorOrDie("metadata.name=foo,metadata.namespace=b"),
			want: []string{"b/foo"},
		},
		"namespace then name": {
			ctx: inNamespace(""), selector: fields.ParseSelectorOrDie("metadata.namespace=b,metadata.name=foo"),
			want: []string{"b/foo"},
		},
		"namespace selector contradicts the request namespace": {
			ctx: inNamespace("a"), selector: fields.ParseSelectorOrDie("metadata.namespace=b"),
		},
		"contradicting names": {
			ctx: inNamespace("a"), selector: fields.ParseSelectorOrDie("metadata.name=foo,metadata.name=bar"),
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			filter, err := ParseFieldSelector(tc.ctx, tc.selector)
			require.NoError(t, err)
			require.NotNil(t, filter)

			var got []string
			for _, obj := range objects {
				// Filter returns true when the object is excluded
				if !filter.Filter(tc.ctx, obj) {
					got = append(got, obj.Namespace+"/"+obj.Name)
				}
			}
			assert.ElementsMatch(t, tc.want, got)
		})
	}
}

func TestParseFieldSelectorRejectsUnsupported(t *testing.T) {
	tests := map[string]string{
		"not equals":    "metadata.name!=foo",
		"empty value":   "metadata.name=",
		"unknown field": "spec.foo=bar",
	}
	for name, selector := range tests {
		t.Run(name, func(t *testing.T) {
			filter, err := ParseFieldSelector(context.Background(), fields.ParseSelectorOrDie(selector))
			require.Error(t, err)
			assert.True(t, apierrors.IsBadRequest(err), "want BadRequest, got %v", err)
			assert.Nil(t, filter)
		})
	}
}

func TestFilterExcludesObjectsWithoutMetadata(t *testing.T) {
	filter, err := ParseFieldSelector(context.Background(), nil)
	require.NoError(t, err)
	assert.True(t, filter.Filter(context.Background(), &runtime.Unknown{}))
}

func TestUpdateResourceVersionAndGeneration(t *testing.T) {
	tests := map[string]struct {
		resourceVersion     string
		wantResourceVersion string
		wantErr             bool
	}{
		"increments":  {resourceVersion: "9", wantResourceVersion: "10"},
		"empty":       {resourceVersion: "", wantErr: true},
		"not numeric": {resourceVersion: "abc", wantErr: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			old := newObject("a", "foo")
			old.ResourceVersion = tc.resourceVersion
			old.Generation = 3
			obj := newObject("a", "foo")

			err := UpdateResourceVersionAndGeneration(obj, old)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantResourceVersion, obj.ResourceVersion)
			assert.Equal(t, int64(4), obj.Generation)
			assert.Equal(t, tc.resourceVersion, old.ResourceVersion, "old object must not change")
			assert.Equal(t, int64(3), old.Generation, "old object must not change")
		})
	}
}

func TestAppendItem(t *testing.T) {
	list := &metav1.PartialObjectMetadataList{}
	v, err := GetListPrt(list)
	require.NoError(t, err)

	AppendItem(v, newObject("a", "foo"))
	AppendItem(v, newObject("a", "bar"))

	require.Len(t, list.Items, 2)
	assert.Equal(t, "foo", list.Items[0].Name)
	assert.Equal(t, "bar", list.Items[1].Name)
}

func TestGetListPrtRejectsNonList(t *testing.T) {
	_, err := GetListPrt(newObject("a", "foo"))
	require.Error(t, err)
}
