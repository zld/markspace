package main

import "strconv"

// flags is a minimal ordered key/value parser for the CLI. Boolean flags carry
// no value; everything else is "--name value".
type flags struct {
	args []string
}

func newFlags(args []string) *flags { return &flags{args: args} }

func (f *flags) stringValue(name string) (string, bool) {
	for i := 0; i < len(f.args)-1; i++ {
		if f.args[i] == name {
			return f.args[i+1], true
		}
	}
	return "", false
}

func (f *flags) intValue(name string, def int) int {
	if v, ok := f.stringValue(name); ok {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func (f *flags) boolValue(name string) bool {
	for _, a := range f.args {
		if a == name {
			return true
		}
	}
	return false
}
