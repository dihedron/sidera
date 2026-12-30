package sdk

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// What a .proto marks with debug_redact is not recorded, at any depth, and bytes
// appear by size; the message that the plugin sends stays as it is.
func TestMessage(t *testing.T) {
	field := func(name string, n int32, kind descriptorpb.FieldDescriptorProto_Type, many, hidden bool) *descriptorpb.FieldDescriptorProto {
		label := descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL
		if many {
			label = descriptorpb.FieldDescriptorProto_LABEL_REPEATED
		}
		f := &descriptorpb.FieldDescriptorProto{Name: &name, Number: &n, Type: &kind, Label: &label, Options: &descriptorpb.FieldOptions{DebugRedact: &hidden}}
		if kind == descriptorpb.FieldDescriptorProto_TYPE_MESSAGE {
			f.TypeName = proto.String(".test.M")
		}
		return f
	}
	str, num, msg := descriptorpb.FieldDescriptorProto_TYPE_STRING, descriptorpb.FieldDescriptorProto_TYPE_INT32, descriptorpb.FieldDescriptorProto_TYPE_MESSAGE
	file, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("m.proto"), Package: proto.String("test"), Syntax: proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("M"), Field: []*descriptorpb.FieldDescriptorProto{
			field("name", 1, str, false, false), field("pin", 2, str, false, true), field("code", 3, num, false, true), field("sub", 4, msg, true, false), field("one", 5, msg, false, false),
		}}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	fields := file.Messages().Get(0).Fields()
	fill := func() *dynamicpb.Message {
		m := dynamicpb.NewMessage(file.Messages().Get(0))
		m.Set(fields.ByName("name"), protoreflect.ValueOfString("web1"))
		m.Set(fields.ByName("pin"), protoreflect.ValueOfString("hidden"))
		m.Set(fields.ByName("code"), protoreflect.ValueOfInt32(4711))
		return m
	}
	m := fill()
	m.Set(fields.ByName("one"), protoreflect.ValueOfMessage(fill()))
	m.Mutable(fields.ByName("sub")).List().Append(protoreflect.ValueOfMessage(fill()))
	before := proto.Clone(m)
	got := string(message(m).GetContent())
	if strings.Contains(got, "hidden") || strings.Contains(got, "4711") || strings.Count(got, "web1") != 3 || strings.Count(got, `"***"`) != 3 {
		t.Errorf("%s", got)
	}
	if !proto.Equal(m, before) {
		t.Error("the message changed")
	}

	inner, _ := anypb.New(wrapperspb.Bytes([]byte("hidden")))
	list := &pluginv1.ExecRequest{Stdin: []byte("hidden!"), Args: []string{"x"}}
	secrets := &pluginv1.CallRequest{Secrets: map[string][]byte{"a": []byte("hidden"), "b": []byte("hidden 2")}}
	for _, c := range []struct {
		m    proto.Message
		want []string
	}{{inner, []string{"(6 bytes)"}}, {list, []string{"(7 bytes)", `"x"`}}, {secrets, []string{"(6 bytes)", "(8 bytes)"}}} {
		got := string(message(c.m).GetContent())
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("no %s in %s", w, got)
			}
		}
		if strings.Contains(got, "aGlkZGVu") {
			t.Errorf("the bytes are there: %s", got)
		}
	}
	if b := message(&anypb.Any{TypeUrl: "x/y.Z", Value: []byte("hidden")}); b.GetContent() != nil || b.GetSize() == 0 {
		t.Errorf("a type that nobody knows: %v", b)
	}
	if b := message("no message"); b.GetContent() != nil {
		t.Errorf("no message: %v", b)
	}
}
