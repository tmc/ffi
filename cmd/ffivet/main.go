// Ffivet reports Go pointers passed to github.com/tmc/ffi calls without being kept
// alive across the call, where the garbage collector could move or free them.
//
// Usage:
//
//	go vet -vettool=$(which ffivet) ./...
//
// or standalone:
//
//	ffivet ./...
//
// See the package doc in analyzer.go for the detection model and its limits.
package main

import "golang.org/x/tools/go/analysis/singlechecker"

func main() { singlechecker.Main(analyzer) }
