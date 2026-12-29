package lang

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// noCall is a provider whose operations a test must never reach.
type noCall struct {
	fake
	t *testing.T
}

func (p noCall) Call(context.Context, Scope, bool, *pluginv1.CallRequest) (*pluginv1.CallResponse, error) {
	p.t.Error("a test reached a plugin")
	return &pluginv1.CallResponse{}, nil
}

func (p noCall) Connect(context.Context, *pluginv1.ConnectRequest) error {
	p.t.Error("a test connected an endpoint")
	return nil
}

func mockRegistry(t *testing.T) *Registry {
	t.Helper()
	text := typ(pluginv1.Kind_KIND_STRING)
	target, local := pluginv1.OperationKind_OPERATION_KIND_TARGET, pluginv1.OperationKind_OPERATION_KIND_LOCAL
	reg, err := NewRegistry(noCall{fake{&pluginv1.Manifest{Name: "p", Operations: []*pluginv1.Operation{
		{Namespace: "t", Name: "pkg", Kind: target, Effect: pluginv1.Effect_EFFECT_ENSURES,
			Input: &pluginv1.Schema{Fields: []*pluginv1.Field{{Name: "name", Type: text, Required: true}, {Name: "state", Type: text, Default: str("present")}}},
			Output: &pluginv1.Schema{Fields: []*pluginv1.Field{
				{Name: "version", Type: text},
				{Name: "n", Type: typ(pluginv1.Kind_KIND_INT)},
				{Name: "ok", Type: typ(pluginv1.Kind_KIND_BOOL)},
				{Name: "f", Type: typ(pluginv1.Kind_KIND_FLOAT)},
				{Name: "b", Type: typ(pluginv1.Kind_KIND_BYTES)},
				{Name: "d", Type: typ(pluginv1.Kind_KIND_DURATION)},
				{Name: "l", Type: &pluginv1.Type{Kind: pluginv1.Kind_KIND_LIST, Elem: text}},
				{Name: "m", Type: &pluginv1.Type{Kind: pluginv1.Kind_KIND_MAP, Elem: text}},
				{Name: "o", Type: &pluginv1.Type{Kind: pluginv1.Kind_KIND_OPTIONAL, Elem: text}},
				{Name: "e", Type: &pluginv1.Type{Kind: pluginv1.Kind_KIND_ENUM, Values: []string{"x", "y"}}},
				{Name: "r", Type: &pluginv1.Type{Kind: pluginv1.Kind_KIND_RECORD, Record: &pluginv1.Schema{Fields: []*pluginv1.Field{{Name: "a", Type: text}}}}},
				{Name: "s", Type: typ(pluginv1.Kind_KIND_SECRET)},
			}}},
		{Namespace: "t", Name: "restart", Kind: target},
		{Namespace: "t", Name: "root", Kind: target, RequiresBecome: true},
		{Namespace: "t", Name: "loc", Kind: local},
		{Namespace: "a", Name: "connect", Kind: pluginv1.OperationKind_OPERATION_KIND_CONNECT},
		{Namespace: "a", Name: "get", Kind: pluginv1.OperationKind_OPERATION_KIND_API},
	}}}, t})
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

var mockLib = testFile("mocks/lib.star")

// runTest runs one test, given without its loads, in test mode.
func runTest(t *testing.T, src, name string) error {
	t.Helper()
	return runTestFile(t, "load(\"@op//t\", \"t\")\nload(\"@op//a\", \"a\")\nload(\"//lib.star\", \"deploy\")\n\n"+src, name)
}

// runTestFile runs one test of main_test.star, whose source is src.
func runTestFile(t *testing.T, src, name string) error {
	t.Helper()
	reg := mockRegistry(t)
	dir := project(t, map[string]string{"lib.star": mockLib, "main_test.star": src})
	l, err := NewLoader(LoaderOptions{Root: dir, Ops: reg.Ops})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	p, err := Load(l, filepath.Join(dir, "main_test.star"), name)
	if err != nil {
		return err
	}
	_, err = p.Run(context.Background(), RunOptions{RunID: "test", Mode: TestMode, Now: TestNow, Registry: reg})
	return err
}

func TestAsUser(t *testing.T) {
	for _, name := range []string{"test_host", "test_required", "test_equality", "test_sets", "test_refuses"} {
		if err := runTestFile(t, testFile("mocks/as_user_test.star"), name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestMocks(t *testing.T) {
	for _, name := range []string{"test_returns", "test_zero_values", "test_answer", "test_fails", "test_answer_fails", "test_last_mock_wins", "test_endpoints", "test_answers_one_at_a_time", "test_an_answer_that_calls", "test_approve"} {
		if err := runTestFile(t, testFile("mocks/pass_test.star"), name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for src, want := range map[string]string{
		// what fails
		"def test_x(ctx):\n    assert.eq(1, 2)\n":                                                               "main_test.star:6: assert.eq: got 1, want 2",
		"def test_x(ctx):\n    assert.eq(1, 2, msg = \"why\")\n":                                                "got 1, want 2: why",
		"def test_x(ctx):\n    assert.ne(1, 1)\n":                                                               "assert.ne: got 1, want anything else",
		"def test_x(ctx):\n    assert.true(0)\n":                                                                "assert.true: got 0",
		"def test_x(ctx):\n    assert.contains([1], 2)\n":                                                       "assert.contains: 2 not in [1]",
		"def test_x(ctx):\n    assert.contains(1, 2)\n":                                                         "assert.contains: unknown binary op",
		"def test_x(ctx):\n    assert.eq(1, \"a\") \n":                                                          "got 1, want \"a\"",
		"def test_x(ctx):\n    assert.fails(lambda: 1)\n":                                                       "assert.fails: lambda did not fail",
		"def test_x(ctx):\n    assert.fails(lambda: fail(\"x\"), \"y\")\n":                                      "the error \"x\" does not contain \"y\"",
		"def test_x(ctx):\n    deploy(ctx, [host(\"w1\")])\n":                                                   "no mock for t.pkg (lib.star:5:18)",
		"def test_x(ctx):\n    attempt(t.pkg, host(\"w1\"), name = \"x\")\n":                                    "no mock for t.pkg",
		"def test_x(ctx):\n    mock.op(\"t.nope\")\n":                                                           "mock.op: no operation t.nope",
		"def test_x(ctx):\n    mock.calls(\"t.nope\")\n":                                                        "mock.calls: no operation t.nope",
		"def test_x(ctx):\n    mock.op(\"t.pkg\", returns = {\"version\": 1})\n":                                "mock.op: t.pkg: returns.version: want string, got int",
		"def test_x(ctx):\n    mock.op(\"t.pkg\", returns = {\"bogus\": 1})\n":                                  "unknown field bogus",
		"def test_x(ctx):\n    mock.op(\"t.pkg\", returns = {1: 1})\n":                                          "returns: want string keys",
		"def test_x(ctx):\n    mock.op(\"t.pkg\", returns = [])\n":                                              "returns: want a dict",
		"def test_x(ctx):\n    mock.op(\"t.restart\", returns = {\"a\": 1})\n":                                  "the operation has no output",
		"def test_x(ctx):\n    mock.op(\"t.pkg\", fails = \"a b\")\n":                                           "is not an error kind",
		"def test_x(ctx):\n    mock.op(\"t.pkg\", fails = 1)\n":                                                 "fails: want an error kind",
		"def test_x(ctx):\n    mock.op(\"t.pkg\", answer = 1)\n":                                                "answer: want a function",
		"def test_x(ctx):\n    mock.op(\"t.loc\", answer = lambda c: 1)\n    t.loc()\n":                         "answer: want a dict, got int",
		"def test_x(ctx):\n    mock.op(\"t.loc\", answer = lambda c: {\"x\": 1})\n    t.loc()\n":                "unknown key \"x\"",
		"def test_x(ctx):\n    mock.op(\"t.loc\", answer = lambda c: {\"changed\": 1})\n    t.loc()\n":          `"changed": wrong type int`,
		"def test_x(ctx):\n    mock.op(\"t.loc\", answer = lambda c: {\"returns\": {\"a\": 1}})\n    t.loc()\n": "the operation has no output",
		"def test_x(ctx):\n    mock.op(\"t.loc\", answer = lambda c: fail(\"boom\"))\n    t.loc()\n":            "answer: ",
	} {
		err := runTest(t, src, "test_x")
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s\nerr = %v\nwant %q", src, err, want)
		}
	}
}

// mock and assert are for test files, and for tests while they run.
func TestMocksOutsideTests(t *testing.T) {
	_, _, err := course(t, runCase{files: courseFiles("def main(ctx):\n    mock.op(\"t.pkg\")\n")})
	wantErr(t, err, "undefined: mock")
	if err := runTest(t, "mock.op(\"t.pkg\")\ndef test_x(ctx):\n    pass\n", "test_x"); err == nil || !strings.Contains(err.Error(), "only inside a test") {
		t.Errorf("err = %v", err)
	}
	// an apply of a test file's function still reaches no mock
	reg := mockRegistry(t)
	dir := project(t, map[string]string{"main_test.star": "def test_x(ctx):\n    mock.calls(\"t.pkg\")\n"})
	l, _ := NewLoader(LoaderOptions{Root: dir, Ops: reg.Ops})
	defer func() { _ = l.Close() }()
	p, err := Load(l, filepath.Join(dir, "main_test.star"), "test_x")
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Run(context.Background(), RunOptions{RunID: "r", Registry: reg})
	wantErr(t, err, "only inside a test")
}

func TestTestsOfAFile(t *testing.T) {
	dir := project(t, map[string]string{
		"a_test.star":   testFile("test-names.star"),
		"a.star":        "x = 1\n",
		"bad_test.star": "x = \n",
	})
	l, err := NewLoader(LoaderOptions{Root: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	names, err := Tests(l, filepath.Join(dir, "a_test.star"))
	if err != nil || strings.Join(names, ",") != "test_b,test_a" {
		t.Fatalf("tests = %v, %v", names, err)
	}
	if _, err := Tests(l, filepath.Join(dir, "a.star")); err == nil {
		t.Error("not a test file")
	}
	if _, err := Tests(l, filepath.Join(dir, "bad_test.star")); err == nil {
		t.Error("a syntax error")
	}
	if _, err := Tests(l, "/elsewhere/x_test.star"); err == nil {
		t.Error("outside the project")
	}
}
