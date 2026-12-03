// Package harnessv1gen owns code generation for the harness proto.
//
// go generate runs its directive without a shell, so the directive is one
// command: go -C changes into proto/ and runs buf from the separate tools
// module (tools/go.mod), which keeps buf's dependencies out of the main
// module. proto/buf.gen.yaml uses opt module= so the generated package
// lands directly in harness/gen/harnessv1. Run it with:
//
//	go generate ./harness/gen/...
//
//go:generate go -C ../../proto tool -modfile=../tools/go.mod buf generate
package harnessv1gen
