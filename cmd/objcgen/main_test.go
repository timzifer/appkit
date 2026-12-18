package main

import "testing"

func TestGoSelName(t *testing.T) {
	for sel, want := range map[string]string{
		"alloc":                               "SelAlloc",
		"setImage:":                           "SelSetImage",
		"initWithTitle:action:keyEquivalent:": "SelInitWithTitleActionKeyEquivalent",
		"dataWithBytes:length:":               "SelDataWithBytesLength",
	} {
		if got := goSelName(sel); got != want {
			t.Errorf("goSelName(%q) = %q, want %q", sel, got, want)
		}
	}
}

func TestGenerateRejectsCollisions(t *testing.T) {
	_, err := generate("x", []entry{
		{line: 1, class: "A", selector: "fooBar"},
		{line: 2, class: "A", selector: "foo:bar:"},
	})
	if err == nil {
		t.Fatal("want an error for two selectors with one Go name")
	}
}
