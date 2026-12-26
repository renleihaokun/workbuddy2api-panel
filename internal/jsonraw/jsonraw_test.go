package jsonraw

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unsafe"
)

func TestSplitAndMarshalObjectEquivalence(t *testing.T) {
	cases := []string{
		`{}`,
		` { "a" : 1 , "b" : "hello" , "c" : [true, false, null, {"k":"v\"\\\""}] } `,
		`{"dup":"first","dup":"second","escaped\"key":"<tag>&value"}`,
		`{"unicode":"\u003cinstructions\u003e","empty":"","slash":"a\\","quote":"a\"b\\\""}`,
		`{"num":-1.23e+4,"arr":[],"obj":{},"nested":{"a":[{"b":"c"}]}}`,
	}
	for _, tc := range cases {
		m, err := SplitObject([]byte(tc))
		if err != nil {
			t.Fatalf("SplitObject(%s): %v", tc, err)
		}
		out, err := MarshalObject(m)
		if err != nil {
			t.Fatalf("MarshalObject(%s): %v", tc, err)
		}
		var want, got any
		if err := json.Unmarshal([]byte(tc), &want); err != nil {
			t.Fatalf("stdlib unmarshal want: %v", err)
		}
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatalf("stdlib unmarshal got (%s): %v", out, err)
		}
		if !reflect.DeepEqual(want, got) {
			t.Fatalf("mismatch for %s:\nwant=%#v\ngot =%#v", tc, want, got)
		}
	}
}

func TestSplitObjectRejectsInvalidAndNonObject(t *testing.T) {
	bad := []string{
		``,
		`[]`,
		`"str"`,
		`null`,
		`123`,
		`{bad}`,
		`{"a":1} trailing`,
		`{"a":1,}`,
		`{"a":"unterminated}`,
	}
	for _, tc := range bad {
		if _, err := SplitObject([]byte(tc)); err == nil {
			t.Errorf("SplitObject(%q) unexpectedly succeeded", tc)
		}
	}
}

func TestSplitAndMarshalArrayEquivalence(t *testing.T) {
	in := []byte(`[1, "a\"b\\c", {"x":[1,2]}, [], {}, null, true]`)
	elems, err := SplitArray(in)
	if err != nil {
		t.Fatalf("SplitArray: %v", err)
	}
	if len(elems) != 7 {
		t.Fatalf("len=%d want 7", len(elems))
	}
	out := MarshalArray(elems)
	var want, got any
	_ = json.Unmarshal(in, &want)
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal out=%s: %v", out, err)
	}
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("array mismatch: want=%#v got=%#v", want, got)
	}
	if empty := MarshalArray(nil); string(empty) != "[]" {
		t.Fatalf("MarshalArray(nil)=%q", empty)
	}
}

func TestSplitArrayRejectsInvalidAndNonArray(t *testing.T) {
	for _, tc := range []string{``, `{}`, `null`, `"x"`, `[1,`, `[1] extra`} {
		if _, err := SplitArray([]byte(tc)); err == nil {
			t.Errorf("SplitArray(%q) unexpectedly succeeded", tc)
		}
	}
}

func TestMarshalObjectPreservesRawHTMLLiterals(t *testing.T) {
	in := []byte(`{"system":"<instructions>a & b</instructions>","other":1}`)
	m, err := SplitObject(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := MarshalObject(m)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "<instructions>a & b</instructions>") {
		t.Fatalf("HTML chars unexpectedly escaped: %s", out)
	}
}

func TestUnmarshalString(t *testing.T) {
	if s, ok := UnmarshalString(json.RawMessage(`"user"`)); !ok || s != "user" {
		t.Fatalf("got (%q,%v)", s, ok)
	}
	if s, ok := UnmarshalString(json.RawMessage(`"a\"b\nc"`)); !ok || s != "a\"b\nc" {
		t.Fatalf("escaped got (%q,%v)", s, ok)
	}
	for _, raw := range []string{`null`, `123`, `{}`, `[]`, `""`} {
		s, ok := UnmarshalString(json.RawMessage(raw))
		if raw == `""` {
			if !ok || s != "" {
				t.Fatalf("empty string got (%q,%v)", s, ok)
			}
		} else if ok {
			t.Fatalf("non-string %s returned ok=true (%q)", raw, s)
		}
	}
}

func TestSplitObjectZeroCopyOnLargePayload(t *testing.T) {
	// 2 MiB base64-like string inside messages should be sliced zero-copy.
	blob := strings.Repeat("QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVo=", 60000)
	var buf bytes.Buffer
	buf.WriteString(`{"model":"cn/deepseek-v4.1-flash","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,`)
	buf.WriteString(blob)
	buf.WriteString(`"}}]}]}`)
	raw := buf.Bytes()

	m, err := SplitObject(raw)
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := SplitArrayTrusted(m["messages"])
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 {
		t.Fatalf("len=%d", len(msgs))
	}
	// Verify backing array pointer falls inside raw (zero-copy).
	base := uintptr(unsafe.Pointer(unsafe.SliceData(raw)))
	elem := uintptr(unsafe.Pointer(unsafe.SliceData(msgs[0])))
	if elem < base || elem >= base+uintptr(len(raw)) {
		t.Fatalf("expected zero-copy subslice inside raw, base=%x elem=%x len=%d", base, elem, len(raw))
	}
	if cap(msgs[0]) < len(blob) {
		t.Fatalf("expected zero-copy subslice, cap=%d", cap(msgs[0]))
	}
}

func TestMarshalObjectWithArray(t *testing.T) {
	in := []byte(`{"z":1,"messages":[{"role":"user"}],"a":"<tag>&ok"}`)
	obj, err := SplitObject(in)
	if err != nil {
		t.Fatal(err)
	}
	elems := []json.RawMessage{
		json.RawMessage(`{"role":"system","content":"<instructions>x & y</instructions>"}`),
		json.RawMessage(`{"role":"user","content":"hi"}`),
	}
	out, err := MarshalObjectWithArray(obj, "messages", elems)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "<instructions>x & y</instructions>") {
		t.Fatalf("HTML chars escaped: %s", out)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("invalid json: %v (%s)", err, out)
	}
	msgs, ok := got["messages"].([]any)
	if !ok || len(msgs) != 2 {
		t.Fatalf("messages = %#v", got["messages"])
	}

	// Inserting an arrayKey absent from obj should include it in sorted key order.
	objNoMsgs, err := SplitObject([]byte(`{"model":"m"}`))
	if err != nil {
		t.Fatal(err)
	}
	out2, err := MarshalObjectWithArray(objNoMsgs, "messages", []json.RawMessage{json.RawMessage(`{"role":"system"}`)})
	if err != nil {
		t.Fatal(err)
	}
	want2 := `{"messages":[{"role":"system"}],"model":"m"}`
	if string(out2) != want2 {
		t.Fatalf("got %s want %s", out2, want2)
	}
	// Empty / nil elems should write [].
	out3, err := MarshalObjectWithArray(objNoMsgs, "messages", nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(out3) != `{"messages":[],"model":"m"}` {
		t.Fatalf("got %s", out3)
	}
}

func TestCloneObjectAndHelpers(t *testing.T) {
	orig, err := SplitObject([]byte(`{"a":true,"b":false,"c":null,"d":"你好"}`))
	if err != nil {
		t.Fatal(err)
	}
	cp := CloneObject(orig)
	cp["a"] = json.RawMessage("false")
	delete(cp, "b")
	if string(orig["a"]) != "true" || string(orig["b"]) != "false" {
		t.Fatalf("CloneObject mutated orig: %#v", orig)
	}
	if v, ok := UnmarshalBool(orig["a"]); !ok || !v {
		t.Fatalf("UnmarshalBool(true) = (%v,%v)", v, ok)
	}
	if v, ok := UnmarshalBool(orig["b"]); !ok || v {
		t.Fatalf("UnmarshalBool(false) = (%v,%v)", v, ok)
	}
	if _, ok := UnmarshalBool(orig["c"]); ok {
		t.Fatalf("UnmarshalBool(null) should fail")
	}
	if !IsNull(orig["c"]) || IsNull(orig["a"]) || !IsNull(nil) {
		t.Fatalf("IsNull unexpected")
	}
	if FirstByte(json.RawMessage(" \n\t{\"k\":1}")) != '{' || FirstByte(json.RawMessage("  ")) != 0 {
		t.Fatalf("FirstByte unexpected")
	}
}

func TestUnmarshalStringEdgeCases(t *testing.T) {
	if s, ok := UnmarshalString(json.RawMessage(`"中文测试"`)); !ok || s != "中文测试" {
		t.Fatalf("utf8 got (%q,%v)", s, ok)
	}
	if _, ok := UnmarshalString(json.RawMessage(`"a" "b"`)); ok {
		t.Fatalf("multi-string should be rejected")
	}
	if _, ok := UnmarshalString(json.RawMessage("\"bad\nnewline\"")); ok {
		t.Fatalf("unescaped control char should be rejected")
	}
	// Invalid UTF-8 bytes inside JSON string must match encoding/json (U+FFFD replacement).
	rawInvalid := json.RawMessage([]byte{'"', 0xff, 'a', '"'})
	var want string
	_ = json.Unmarshal(rawInvalid, &want)
	got, ok := UnmarshalString(rawInvalid)
	if !ok || got != want {
		t.Fatalf("invalid utf8: got (%q,%v) want %q", got, ok, want)
	}
	// Non-JSON Unicode whitespace must NOT be stripped as JSON whitespace.
	nbspNull := json.RawMessage("\u00a0null")
	if IsNull(nbspNull) {
		t.Fatalf("IsNull must reject non-JSON U+00A0 whitespace")
	}
	if _, ok := UnmarshalString(json.RawMessage("\v\"hi\"")); ok {
		t.Fatalf("UnmarshalString must reject non-JSON \\v whitespace")
	}
	if _, ok := UnmarshalBool(json.RawMessage("\ftrue")); ok {
		t.Fatalf("UnmarshalBool must reject non-JSON \\f whitespace")
	}
}

func TestSplitObjectCoercesInvalidUTF8KeyAndDeduplicates(t *testing.T) {
	// Invalid UTF-8 byte 0xff in key must coerce to U+FFFD like encoding/json so
	// SplitObject -> MarshalObject never produces duplicate JSON keys.
	in := []byte{'{', '"', 0xff, '"', ':', '1', ',', '"', '\\', 'u', 'f', 'f', 'f', 'd', '"', ':', '2', '}'}
	obj, err := SplitObject(in)
	if err != nil {
		t.Fatalf("SplitObject: %v", err)
	}
	if len(obj) != 1 {
		t.Fatalf("expected 1 deduplicated key, got %d: %#v", len(obj), obj)
	}
	out, err := MarshalObject(obj)
	if err != nil {
		t.Fatalf("MarshalObject: %v", err)
	}
	var want, got map[string]any
	if err := json.Unmarshal(in, &want); err != nil {
		t.Fatalf("stdlib unmarshal want: %v", err)
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("stdlib unmarshal got: %v (%s)", err, out)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mismatch: got=%#v want=%#v (raw=%s)", got, want, out)
	}
	if strings.Count(string(out), "\ufffd") != 1 {
		t.Fatalf("expected single key in output, got %s", out)
	}
}
