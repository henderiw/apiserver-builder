package utils

import (
	"context"
	"fmt"
	"reflect"
	"strconv"

	"github.com/henderiw/apiserver-builder/pkg/builder/resource"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/conversion"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/selection"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/apiserver/pkg/registry/generic"
	"k8s.io/apiserver/pkg/storage"
)

// MatchPackageRevision is the filter used by the generic etcd backend to watch events
// from etcd to clients of the apiserver only interested in specific labels/fields.
func Match(label labels.Selector, field fields.Selector) storage.SelectionPredicate {
	return storage.SelectionPredicate{
		Label:    label,
		Field:    field,
		GetAttrs: GetAttrs,
	}
}

// GetAttrs returns labels.Set, fields.Set, and error in case the given runtime.Object is not a ObjectMetaProvider
func GetAttrs(obj runtime.Object) (labels.Set, fields.Set, error) {
	provider, ok := obj.(resource.Object)
	if !ok {
		return nil, nil, fmt.Errorf("given object of type %T does not have metadata", obj)
	}
	om := provider.GetObjectMeta()
	return om.GetLabels(), SelectableFields(om), nil
}

// SelectableFields returns a field set that represents the object.
func SelectableFields(obj *metav1.ObjectMeta) fields.Set {
	return generic.ObjectMetaFieldsSet(obj, true)
}

// ParseFieldSelector converts a client-provided field selector, combined with the
// namespace of the request, into a resource.Filter.
//
// Only equality on metadata.name and metadata.namespace is supported. All
// constraints are ANDed. The returned filter is never nil when err is nil; without
// any constraint it selects every object.
func ParseFieldSelector(ctx context.Context, fieldSelector fields.Selector) (resource.Filter, error) {
	filter := &storerFilter{}

	if namespace, ok := genericapirequest.NamespaceFrom(ctx); ok && namespace != "" {
		filter.requireNamespace(namespace)
	}
	if fieldSelector == nil {
		return filter, nil
	}

	for _, requirement := range fieldSelector.Requirements() {
		switch requirement.Operator {
		case selection.Equals, selection.DoubleEquals:
			if requirement.Value == "" {
				return nil, apierrors.NewBadRequest(fmt.Sprintf("unsupported fieldSelector value %q for field %q with operator %q", requirement.Value, requirement.Field, requirement.Operator))
			}
		default:
			return nil, apierrors.NewBadRequest(fmt.Sprintf("unsupported fieldSelector operator %q for field %q", requirement.Operator, requirement.Field))
		}

		switch requirement.Field {
		case "metadata.name":
			filter.requireName(requirement.Value)
		case "metadata.namespace":
			filter.requireNamespace(requirement.Value)
		default:
			return nil, apierrors.NewBadRequest(fmt.Sprintf("unknown fieldSelector field %q", requirement.Field))
		}
	}

	return filter, nil
}

// storerFilter selects objects on name and namespace. An empty value matches everything.
type storerFilter struct {
	// name filters by the name of the objects
	name string

	// namespace filters by the namespace of the objects
	namespace string

	// matchNone is set when the constraints contradict each other, e.g. a request
	// in namespace "a" with the field selector metadata.namespace=b
	matchNone bool
}

func (r *storerFilter) requireName(name string) {
	if r.name != "" && r.name != name {
		r.matchNone = true
	}
	r.name = name
}

func (r *storerFilter) requireNamespace(namespace string) {
	if r.namespace != "" && r.namespace != namespace {
		r.matchNone = true
	}
	r.namespace = namespace
}

// Filter reports whether obj must be EXCLUDED from the result: true drops the
// object, false keeps it. Objects without object metadata are always excluded.
func (r *storerFilter) Filter(ctx context.Context, obj runtime.Object) bool {
	if r.matchNone {
		return true
	}
	accessor, err := meta.Accessor(obj)
	if err != nil {
		return true
	}
	if r.name != "" && accessor.GetName() != r.name {
		return true
	}
	if r.namespace != "" && accessor.GetNamespace() != r.namespace {
		return true
	}
	return false
}

func UpdateResourceVersionAndGeneration(obj, old runtime.Object) error {
	accessorNew, err := meta.Accessor(obj)
	if err != nil {
		return err
	}
	accessorOld, err := meta.Accessor(old)
	if err != nil {
		return err
	}
	if err := updateResourceVersion(accessorNew, accessorOld); err != nil {
		return err
	}
	updateGeneration(accessorNew, accessorOld)
	return nil
}

func UpdateResourceVersion(obj, old runtime.Object) error {
	accessorNew, err := meta.Accessor(obj)
	if err != nil {
		return err
	}
	accessorOld, err := meta.Accessor(old)
	if err != nil {
		return err
	}
	if err := updateResourceVersion(accessorNew, accessorOld); err != nil {
		return err
	}
	updateGeneration(accessorNew, accessorOld)
	return nil
}

func updateResourceVersion(new, old metav1.Object) error {
	resourceVersion, err := strconv.Atoi(old.GetResourceVersion())
	if err != nil {
		return err
	}
	resourceVersion++
	new.SetResourceVersion(strconv.Itoa(resourceVersion))
	return nil
}

func updateGeneration(new, old metav1.Object) {
	generation := old.GetGeneration()
	generation++
	new.SetGeneration(generation)
}

func GetListPrt(listObj runtime.Object) (reflect.Value, error) {
	listPtr, err := meta.GetItemsPtr(listObj)
	if err != nil {
		return reflect.Value{}, err
	}
	v, err := conversion.EnforcePtr(listPtr)
	if err != nil || v.Kind() != reflect.Slice {
		return reflect.Value{}, fmt.Errorf("need ptr to slice: %v", err)
	}
	return v, nil
}

func AppendItem(v reflect.Value, obj runtime.Object) {
	v.Set(reflect.Append(v, reflect.ValueOf(obj).Elem()))
}
