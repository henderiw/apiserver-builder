package smoke

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"sync"

	"github.com/henderiw/apiserver-builder/pkg/builder/utils"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/apimachinery/pkg/watch"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/apiserver/pkg/registry/rest"
	"k8s.io/kube-openapi/pkg/common"
	"k8s.io/kube-openapi/pkg/validation/spec"
)

var (
	widgetGVR = schema.GroupVersionResource{Group: "smoke.example.com", Version: "v1", Resource: "widgets"}
	widgetGVK = widgetGVR.GroupVersion().WithKind("Widget")
)

// Widget is a minimal namespaced resource.
type Widget struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec WidgetSpec `json:"spec,omitempty"`
}

type WidgetSpec struct {
	Color string `json:"color,omitempty"`
	Size  int64  `json:"size,omitempty"`
}

type WidgetList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []Widget `json:"items"`
}

func (w *Widget) DeepCopy() *Widget {
	out := *w
	w.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	return &out
}

func (w *Widget) DeepCopyObject() runtime.Object { return w.DeepCopy() }

func (l *WidgetList) DeepCopyObject() runtime.Object {
	out := *l
	l.ListMeta.DeepCopyInto(&out.ListMeta)
	out.Items = make([]Widget, 0, len(l.Items))
	for i := range l.Items {
		out.Items = append(out.Items, *l.Items[i].DeepCopy())
	}
	return &out
}

func (w *Widget) GetObjectMeta() *metav1.ObjectMeta                    { return &w.ObjectMeta }
func (w *Widget) NamespaceScoped() bool                                { return true }
func (w *Widget) New() runtime.Object                                  { return &Widget{} }
func (w *Widget) NewList() runtime.Object                              { return &WidgetList{} }
func (w *Widget) GetGroupVersionResource() schema.GroupVersionResource { return widgetGVR }
func (w *Widget) IsStorageVersion() bool                               { return true }

// goTypeName returns the name openapi-gen uses as definition key, e.g. path/to/pkg.Widget
func goTypeName(obj any) string {
	t := reflect.TypeOf(obj)
	return t.PkgPath() + "." + t.Name()
}

// widgetDefinitions is what openapi-gen would generate for the types above.
func widgetDefinitions(ref common.ReferenceCallback) map[string]common.OpenAPIDefinition {
	object := func(props map[string]spec.Schema, deps ...string) common.OpenAPIDefinition {
		return common.OpenAPIDefinition{
			Schema:       spec.Schema{SchemaProps: spec.SchemaProps{Type: []string{"object"}, Properties: props}},
			Dependencies: deps,
		}
	}
	scalar := func(typ, format string) spec.Schema {
		return spec.Schema{SchemaProps: spec.SchemaProps{Type: []string{typ}, Format: format}}
	}
	refTo := func(name string) spec.Schema {
		return spec.Schema{SchemaProps: spec.SchemaProps{Default: map[string]any{}, Ref: ref(name)}}
	}

	widget, widgetSpec := goTypeName(Widget{}), goTypeName(WidgetSpec{})
	objectMeta, listMeta := metav1.ObjectMeta{}.OpenAPIModelName(), metav1.ListMeta{}.OpenAPIModelName()
	item := refTo(widget)

	return map[string]common.OpenAPIDefinition{
		widget: object(map[string]spec.Schema{
			"apiVersion": scalar("string", ""),
			"kind":       scalar("string", ""),
			"metadata":   refTo(objectMeta),
			"spec":       refTo(widgetSpec),
		}, objectMeta, widgetSpec),
		widgetSpec: object(map[string]spec.Schema{
			"color": scalar("string", ""),
			"size":  scalar("integer", "int64"),
		}),
		goTypeName(WidgetList{}): object(map[string]spec.Schema{
			"apiVersion": scalar("string", ""),
			"kind":       scalar("string", ""),
			"metadata":   refTo(listMeta),
			"items": {SchemaProps: spec.SchemaProps{
				Type:  []string{"array"},
				Items: &spec.SchemaOrArray{Schema: &item},
			}},
		}, listMeta, widget),
	}
}

// widgetStore is an in-memory storage for Widgets.
type widgetStore struct {
	rest.TableConvertor

	mu          sync.Mutex
	rv          int
	objects     map[types.NamespacedName]*Widget
	broadcaster *watch.Broadcaster
}

var (
	_ rest.Storage              = &widgetStore{}
	_ rest.Scoper               = &widgetStore{}
	_ rest.SingularNameProvider = &widgetStore{}
	_ rest.Getter               = &widgetStore{}
	_ rest.Lister               = &widgetStore{}
	_ rest.CreaterUpdater       = &widgetStore{}
	_ rest.GracefulDeleter      = &widgetStore{}
	_ rest.Watcher              = &widgetStore{}
)

func newWidgetStore() *widgetStore {
	return &widgetStore{
		TableConvertor: rest.NewDefaultTableConvertor(widgetGVR.GroupResource()),
		objects:        map[types.NamespacedName]*Widget{},
		broadcaster:    watch.NewBroadcaster(100, watch.WaitIfChannelFull),
	}
}

func (s *widgetStore) New() runtime.Object     { return &Widget{} }
func (s *widgetStore) NewList() runtime.Object { return &WidgetList{} }
func (s *widgetStore) Destroy()                {}
func (s *widgetStore) NamespaceScoped() bool   { return true }
func (s *widgetStore) GetSingularName() string { return "widget" }

func key(ctx context.Context, name string) types.NamespacedName {
	return types.NamespacedName{Namespace: genericapirequest.NamespaceValue(ctx), Name: name}
}

// save stores obj with the next resourceVersion. The lock must be held.
func (s *widgetStore) save(k types.NamespacedName, obj *Widget, event watch.EventType) (*Widget, error) {
	s.rv++
	obj = obj.DeepCopy()
	obj.ResourceVersion = strconv.Itoa(s.rv)
	s.objects[k] = obj
	return obj.DeepCopy(), s.broadcaster.Action(event, obj.DeepCopy())
}

func (s *widgetStore) Get(ctx context.Context, name string, _ *metav1.GetOptions) (runtime.Object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	obj, ok := s.objects[key(ctx, name)]
	if !ok {
		return nil, apierrors.NewNotFound(widgetGVR.GroupResource(), name)
	}
	return obj.DeepCopy(), nil
}

func (s *widgetStore) List(ctx context.Context, opts *metainternalversion.ListOptions) (runtime.Object, error) {
	filter, err := utils.ParseFieldSelector(ctx, opts.FieldSelector)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	list := &WidgetList{Items: []Widget{}}
	list.ResourceVersion = strconv.Itoa(s.rv)
	for _, obj := range s.objects {
		if !filter.Filter(ctx, obj) {
			list.Items = append(list.Items, *obj.DeepCopy())
		}
	}
	return list, nil
}

func (s *widgetStore) Watch(ctx context.Context, opts *metainternalversion.ListOptions) (watch.Interface, error) {
	filter, err := utils.ParseFieldSelector(ctx, opts.FieldSelector)
	if err != nil {
		return nil, err
	}
	w, err := s.broadcaster.Watch()
	if err != nil {
		return nil, err
	}
	return watch.Filter(w, func(e watch.Event) (watch.Event, bool) {
		return e, !filter.Filter(ctx, e.Object)
	}), nil
}

func (s *widgetStore) Create(ctx context.Context, obj runtime.Object, validate rest.ValidateObjectFunc, _ *metav1.CreateOptions) (runtime.Object, error) {
	w, ok := obj.(*Widget)
	if !ok {
		return nil, fmt.Errorf("unexpected object %T", obj)
	}
	if validate != nil {
		if err := validate(ctx, obj); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key(ctx, w.Name)
	if _, exists := s.objects[k]; exists {
		return nil, apierrors.NewAlreadyExists(widgetGVR.GroupResource(), w.Name)
	}
	return s.create(k, w)
}

// create stores a new object. The lock must be held.
func (s *widgetStore) create(k types.NamespacedName, w *Widget) (*Widget, error) {
	w.Namespace = k.Namespace
	w.UID = uuid.NewUUID()
	w.CreationTimestamp = metav1.Now()
	return s.save(k, w, watch.Added)
}

func (s *widgetStore) Update(ctx context.Context, name string, info rest.UpdatedObjectInfo, _ rest.ValidateObjectFunc, _ rest.ValidateObjectUpdateFunc, forceAllowCreate bool, _ *metav1.UpdateOptions) (runtime.Object, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key(ctx, name)
	old, exists := s.objects[k]
	if !exists {
		if !forceAllowCreate {
			return nil, false, apierrors.NewNotFound(widgetGVR.GroupResource(), name)
		}
		old = &Widget{}
	}
	obj, err := info.UpdatedObject(ctx, old.DeepCopy())
	if err != nil {
		return nil, false, err
	}
	w, ok := obj.(*Widget)
	if !ok {
		return nil, false, fmt.Errorf("unexpected object %T", obj)
	}
	if !exists {
		created, err := s.create(k, w)
		if err != nil {
			return nil, false, err
		}
		return created, true, nil
	}
	if w.ResourceVersion != "" && w.ResourceVersion != old.ResourceVersion {
		return nil, false, apierrors.NewConflict(widgetGVR.GroupResource(), name, fmt.Errorf("resourceVersion mismatch"))
	}
	updated, err := s.save(k, w, watch.Modified)
	if err != nil {
		return nil, false, err
	}
	return updated, false, nil
}

func (s *widgetStore) Delete(ctx context.Context, name string, _ rest.ValidateObjectFunc, _ *metav1.DeleteOptions) (runtime.Object, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key(ctx, name)
	obj, ok := s.objects[k]
	if !ok {
		return nil, false, apierrors.NewNotFound(widgetGVR.GroupResource(), name)
	}
	delete(s.objects, k)
	return obj, true, s.broadcaster.Action(watch.Deleted, obj.DeepCopy())
}
