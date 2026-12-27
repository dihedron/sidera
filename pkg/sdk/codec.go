package sdk

import (
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// Secret is a resolved secret. It prints as <secret>; keep it out of logs,
// errors, argv and the environment.
type Secret []byte

func (Secret) String() string   { return "<secret>" }
func (Secret) GoString() string { return "<secret>" }

// Path is a path on the target, normalised.
type Path string

// tagName is the struct tag fields are declared with:
// `sidera:"name[,required][,enum=a|b][,default=x][,known_after_apply][,project_file]"`.
const tagName = "sidera"

// maxDepth bounds the nesting of types, and so refuses recursive ones.
const maxDepth = 16

var (
	secretType   = reflect.TypeFor[Secret]()
	pathType     = reflect.TypeFor[Path]()
	durationType = reflect.TypeFor[time.Duration]()
)

type tag struct {
	name                  string
	required, known, file bool
	enum                  []string
	def                   *string
}

// parseTag reads the tag of a field: its name, then its options. An unknown
// option is an error, so that a misspelt "required" does not pass for an
// optional field.
func parseTag(f reflect.StructField) (tag, error) {
	s, ok := f.Tag.Lookup(tagName)
	if !ok {
		return tag{}, fmt.Errorf("field %s has no %s tag", f.Name, tagName)
	}
	parts := strings.Split(s, ",")
	t := tag{name: parts[0]}
	if t.name == "" {
		return t, fmt.Errorf("field %s: no name in its tag", f.Name)
	}
	for _, p := range parts[1:] {
		k, v, _ := strings.Cut(p, "=")
		switch k {
		case "required":
			t.required = true
		case "known_after_apply":
			t.known = true
		case "project_file":
			t.file = true
		case "enum":
			t.enum = strings.Split(v, "|")
		case "default":
			t.def = &v
		default:
			return t, fmt.Errorf("field %s: unknown option %q", f.Name, p)
		}
	}
	return t, nil
}

// schemaOf derives the schema of struct T, as an input or an output.
func schemaOf[T any](output bool) (*pluginv1.Schema, error) {
	return structSchema(reflect.TypeFor[T](), output, 0)
}

// structSchema is the schema of a struct, a field for each of its own. It
// refuses options that mean nothing where they are: required and default in
// an output, known_after_apply in an input or below the top level,
// project_file anywhere but in a string at the top of an input. depth counts
// the structs around t.
func structSchema(t reflect.Type, output bool, depth int) (*pluginv1.Schema, error) {
	if t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("%s is not a struct", t)
	}
	if depth > maxDepth {
		return nil, fmt.Errorf("%s: nested deeper than %d", t, maxDepth)
	}
	s := &pluginv1.Schema{}
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			return nil, fmt.Errorf("field %s is not exported", f.Name)
		}
		tg, err := parseTag(f)
		if err != nil {
			return nil, err
		}
		if output && (tg.required || tg.def != nil) {
			return nil, fmt.Errorf("field %s: required and default are for inputs", f.Name)
		}
		if tg.known && (!output || depth > 0) {
			return nil, fmt.Errorf("field %s: known_after_apply is for the top-level fields of outputs", f.Name)
		}
		if tg.file && (output || depth > 0 || f.Type.Kind() != reflect.String) {
			return nil, fmt.Errorf("field %s: project_file is for the top-level string fields of inputs", f.Name)
		}
		ty, err := typeOf(f.Type, output, depth)
		if err != nil {
			return nil, fmt.Errorf("field %s: %w", f.Name, err)
		}
		if tg.enum != nil {
			if ty.GetKind() != pluginv1.Kind_KIND_STRING {
				return nil, fmt.Errorf("field %s: enum needs a string", f.Name)
			}
			ty = &pluginv1.Type{Kind: pluginv1.Kind_KIND_ENUM, Values: tg.enum}
		}
		pf := &pluginv1.Field{Name: tg.name, Type: ty, Required: tg.required, KnownAfterApply: tg.known, ProjectFile: tg.file, Doc: f.Tag.Get("doc")}
		if tg.def != nil {
			if pf.Default, err = parseDefault(ty, *tg.def); err != nil {
				return nil, fmt.Errorf("field %s: default %q: %w", f.Name, *tg.def, err)
			}
		}
		s.Fields = append(s.Fields, pf)
	}
	return s, nil
}

// typeOf is the schema type for a Go type: a pointer is optional, a slice a
// list, []byte bytes, and a struct a record. Secret, Path and time.Duration
// have types of their own.
func typeOf(t reflect.Type, output bool, depth int) (*pluginv1.Type, error) {
	if depth > maxDepth {
		return nil, fmt.Errorf("%s: nested deeper than %d", t, maxDepth)
	}
	kind := func(k pluginv1.Kind) (*pluginv1.Type, error) { return &pluginv1.Type{Kind: k}, nil }
	of := func(k pluginv1.Kind) (*pluginv1.Type, error) {
		e, err := typeOf(t.Elem(), output, depth+1)
		return &pluginv1.Type{Kind: k, Elem: e}, err
	}
	switch t {
	case secretType:
		return kind(pluginv1.Kind_KIND_SECRET)
	case pathType:
		return kind(pluginv1.Kind_KIND_PATH)
	case durationType:
		return kind(pluginv1.Kind_KIND_DURATION)
	}
	switch t.Kind() {
	case reflect.Bool:
		return kind(pluginv1.Kind_KIND_BOOL)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return kind(pluginv1.Kind_KIND_INT)
	case reflect.Float32, reflect.Float64:
		return kind(pluginv1.Kind_KIND_FLOAT)
	case reflect.String:
		return kind(pluginv1.Kind_KIND_STRING)
	case reflect.Pointer:
		return of(pluginv1.Kind_KIND_OPTIONAL)
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			return kind(pluginv1.Kind_KIND_BYTES)
		}
		return of(pluginv1.Kind_KIND_LIST)
	case reflect.Map:
		if t.Key().Kind() == reflect.String {
			return of(pluginv1.Kind_KIND_MAP)
		}
	case reflect.Struct:
		r, err := structSchema(t, output, depth+1)
		return &pluginv1.Type{Kind: pluginv1.Kind_KIND_RECORD, Record: r}, err
	}
	return nil, fmt.Errorf("type %s has no schema type", t)
}

// parseDefault reads the default in a tag as a value of type t.
func parseDefault(t *pluginv1.Type, s string) (*pluginv1.Value, error) {
	switch t.GetKind() {
	case pluginv1.Kind_KIND_BOOL:
		b, err := strconv.ParseBool(s)
		return &pluginv1.Value{Kind: &pluginv1.Value_Bool{Bool: b}}, err
	case pluginv1.Kind_KIND_INT:
		i, err := strconv.ParseInt(s, 10, 64)
		return &pluginv1.Value{Kind: &pluginv1.Value_Int{Int: i}}, err
	case pluginv1.Kind_KIND_FLOAT:
		f, err := strconv.ParseFloat(s, 64)
		return &pluginv1.Value{Kind: &pluginv1.Value_Float{Float: f}}, err
	case pluginv1.Kind_KIND_ENUM:
		if !slices.Contains(t.GetValues(), s) {
			return nil, fmt.Errorf("not one of %s", strings.Join(t.GetValues(), ", "))
		}
	case pluginv1.Kind_KIND_DURATION:
		if _, err := time.ParseDuration(s); err != nil {
			return nil, err
		}
	case pluginv1.Kind_KIND_STRING, pluginv1.Kind_KIND_PATH:
	default:
		return nil, fmt.Errorf("no default for this type")
	}
	return &pluginv1.Value{Kind: &pluginv1.Value_String_{String_: s}}, nil
}

// decode reads a message into a T. The engine has validated it against the
// schema; what does not fit the Go types (an int8 of 300) is an error here.
func decode[T any](m *pluginv1.Map, secrets map[string][]byte) (T, error) {
	var out T
	err := decodeStruct(m, secrets, "", reflect.ValueOf(&out).Elem())
	return out, err
}

// decodeStruct fills the struct rv from the fields of m; at is its place in
// the whole message, where the secrets are looked up.
func decodeStruct(m *pluginv1.Map, secrets map[string][]byte, at string, rv reflect.Value) error {
	for i := range rv.NumField() {
		tg, err := parseTag(rv.Type().Field(i))
		if err != nil {
			return err
		}
		if err := decodeValue(m.GetFields()[tg.name], secrets, join(at, tg.name), rv.Field(i)); err != nil {
			return err
		}
	}
	return nil
}

// join is the place of a field in what surrounds it, as in a.b. The engine
// names the places of secrets in the same way.
func join(at, name string) string {
	if at == "" {
		return name
	}
	return at + "." + name
}

// decodeValue puts v into rv. A secret comes from secrets, by its place. A
// value that is absent leaves the zero value, or a nil pointer. A number that
// does not fit the Go type is an error.
func decodeValue(v *pluginv1.Value, secrets map[string][]byte, at string, rv reflect.Value) error {
	if rv.Type() == secretType {
		if s, ok := secrets[at]; ok {
			rv.SetBytes(s)
		}
		return nil
	}
	if rv.Kind() == reflect.Pointer {
		e := reflect.New(rv.Type().Elem())
		if v.GetKind() == nil {
			if _, ok := secrets[at]; !ok {
				return nil // absent
			}
		}
		rv.Set(e)
		return decodeValue(v, secrets, at, e.Elem())
	}
	wrong := func() error { return fmt.Errorf("%s: cannot read %T as %s", at, v.GetKind(), rv.Type()) }
	if rv.Type() == durationType {
		x, ok := v.GetKind().(*pluginv1.Value_String_)
		if !ok {
			if v.GetKind() == nil {
				return nil
			}
			return wrong()
		}
		d, err := time.ParseDuration(x.String_)
		if err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
		rv.SetInt(int64(d))
		return nil
	}
	switch x := v.GetKind().(type) {
	case nil:
		return nil // not given: the zero value
	case *pluginv1.Value_Bool:
		if rv.Kind() != reflect.Bool {
			return wrong()
		}
		rv.SetBool(x.Bool)
	case *pluginv1.Value_Int:
		switch {
		case rv.CanInt():
			if rv.OverflowInt(x.Int) {
				return fmt.Errorf("%s: %d is out of range", at, x.Int)
			}
			rv.SetInt(x.Int)
		case rv.CanUint():
			if x.Int < 0 || rv.OverflowUint(uint64(x.Int)) {
				return fmt.Errorf("%s: %d is out of range", at, x.Int)
			}
			rv.SetUint(uint64(x.Int))
		default:
			return wrong()
		}
	case *pluginv1.Value_Float:
		if !rv.CanFloat() {
			return wrong()
		}
		rv.SetFloat(x.Float)
	case *pluginv1.Value_String_:
		if rv.Kind() != reflect.String {
			return wrong()
		}
		rv.SetString(x.String_)
	case *pluginv1.Value_Bytes:
		if rv.Kind() != reflect.Slice || rv.Type().Elem().Kind() != reflect.Uint8 {
			return wrong()
		}
		rv.SetBytes(x.Bytes)
	case *pluginv1.Value_List:
		if rv.Kind() != reflect.Slice {
			return wrong()
		}
		items := x.List.GetItems()
		rv.Set(reflect.MakeSlice(rv.Type(), len(items), len(items)))
		for i, e := range items {
			if err := decodeValue(e, secrets, fmt.Sprintf("%s[%d]", at, i), rv.Index(i)); err != nil {
				return err
			}
		}
	case *pluginv1.Value_Map:
		switch rv.Kind() {
		case reflect.Struct:
			return decodeStruct(x.Map, secrets, at, rv)
		case reflect.Map:
			rv.Set(reflect.MakeMap(rv.Type()))
			for k, e := range x.Map.GetFields() {
				ev := reflect.New(rv.Type().Elem()).Elem()
				if err := decodeValue(e, secrets, fmt.Sprintf("%s[%q]", at, k), ev); err != nil {
					return err
				}
				rv.SetMapIndex(reflect.ValueOf(k).Convert(rv.Type().Key()), ev)
			}
		default:
			return wrong()
		}
	}
	return nil
}

// encode writes a struct as a message and the secrets apart; predicted
// leaves out the fields known after apply.
func encode[T any](v T, predicted bool) (*pluginv1.Map, map[string][]byte, error) {
	secrets := map[string][]byte{}
	m, err := encodeStruct(reflect.ValueOf(v), "", secrets, predicted)
	return m, secrets, err
}

// encodeStruct is the reverse of decodeStruct. In a predicted output it
// leaves out the fields that are known after apply only, and the engine makes
// them unknown.
func encodeStruct(rv reflect.Value, at string, secrets map[string][]byte, predicted bool) (*pluginv1.Map, error) {
	m := &pluginv1.Map{Fields: map[string]*pluginv1.Value{}}
	for i := range rv.NumField() {
		tg, err := parseTag(rv.Type().Field(i))
		if err != nil {
			return nil, err
		}
		if predicted && tg.known {
			continue
		}
		if m.Fields[tg.name], err = encodeValue(rv.Field(i), join(at, tg.name), secrets); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// encodeValue is the reverse of decodeValue: the secrets go to the map, by
// their place, and leave an empty value where they were.
func encodeValue(rv reflect.Value, at string, secrets map[string][]byte) (*pluginv1.Value, error) {
	str := func(s string) *pluginv1.Value { return &pluginv1.Value{Kind: &pluginv1.Value_String_{String_: s}} }
	switch rv.Type() {
	case secretType:
		secrets[at] = rv.Bytes()
		return &pluginv1.Value{}, nil
	case durationType:
		return str(time.Duration(rv.Int()).String()), nil
	}
	switch rv.Kind() {
	case reflect.Pointer:
		if rv.IsNil() {
			return &pluginv1.Value{}, nil
		}
		return encodeValue(rv.Elem(), at, secrets)
	case reflect.Bool:
		return &pluginv1.Value{Kind: &pluginv1.Value_Bool{Bool: rv.Bool()}}, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return &pluginv1.Value{Kind: &pluginv1.Value_Int{Int: rv.Int()}}, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if rv.Uint() > math.MaxInt64 {
			return nil, fmt.Errorf("%s: %d is out of range", at, rv.Uint())
		}
		return &pluginv1.Value{Kind: &pluginv1.Value_Int{Int: int64(rv.Uint())}}, nil //nolint:gosec // checked above
	case reflect.Float32, reflect.Float64:
		return &pluginv1.Value{Kind: &pluginv1.Value_Float{Float: rv.Float()}}, nil
	case reflect.String:
		return str(strings.ToValidUTF8(rv.String(), "\uFFFD")), nil // protobuf refuses anything else
	case reflect.Slice:
		if rv.Type().Elem().Kind() == reflect.Uint8 {
			return &pluginv1.Value{Kind: &pluginv1.Value_Bytes{Bytes: rv.Bytes()}}, nil
		}
		l := &pluginv1.List{}
		for i := range rv.Len() {
			e, err := encodeValue(rv.Index(i), fmt.Sprintf("%s[%d]", at, i), secrets)
			if err != nil {
				return nil, err
			}
			l.Items = append(l.Items, e)
		}
		return &pluginv1.Value{Kind: &pluginv1.Value_List{List: l}}, nil
	case reflect.Map:
		m := &pluginv1.Map{Fields: map[string]*pluginv1.Value{}}
		for it := rv.MapRange(); it.Next(); {
			k := it.Key().String()
			e, err := encodeValue(it.Value(), fmt.Sprintf("%s[%q]", at, k), secrets)
			if err != nil {
				return nil, err
			}
			m.Fields[k] = e
		}
		return &pluginv1.Value{Kind: &pluginv1.Value_Map{Map: m}}, nil
	case reflect.Struct:
		m, err := encodeStruct(rv, at, secrets, false)
		return &pluginv1.Value{Kind: &pluginv1.Value_Map{Map: m}}, err
	}
	return nil, fmt.Errorf("%s: type %s has no value", at, rv.Type())
}

// plain converts fleet variables.
func plain(v any, at string, depth int) (*pluginv1.Value, error) {
	if depth > maxDepth {
		return nil, fmt.Errorf("%s: nested deeper than %d", at, maxDepth)
	}
	switch x := v.(type) {
	case nil:
		return &pluginv1.Value{}, nil
	case []any:
		l := &pluginv1.List{}
		for i, e := range x {
			p, err := plain(e, fmt.Sprintf("%s[%d]", at, i), depth+1)
			if err != nil {
				return nil, err
			}
			l.Items = append(l.Items, p)
		}
		return &pluginv1.Value{Kind: &pluginv1.Value_List{List: l}}, nil
	case map[string]any:
		m := &pluginv1.Map{Fields: map[string]*pluginv1.Value{}}
		for k, e := range x {
			p, err := plain(e, fmt.Sprintf("%s[%q]", at, k), depth+1)
			if err != nil {
				return nil, err
			}
			m.Fields[k] = p
		}
		return &pluginv1.Value{Kind: &pluginv1.Value_Map{Map: m}}, nil
	case bool, int, int32, int64, float64, string:
		return encodeValue(reflect.ValueOf(x), at, nil)
	}
	return nil, fmt.Errorf("%s: a variable cannot hold a %T", at, v)
}
