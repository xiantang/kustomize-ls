package kustomize

import (
	"io"
	"testing"

	yaml "go.yaml.in/yaml/v3"
)

func TestParseDecoderPanic(t *testing.T) {
	f, err := parse([]byte("resources: [app.yaml]\n"), func(io.Reader) *yaml.Decoder {
		panic("decoder initialization failed")
	})
	if f != nil || err == nil || err.Error() != "yaml parser panic: decoder initialization failed" {
		t.Fatalf("got file=%+v, err=%v", f, err)
	}
}

type panicReader struct{}

func (panicReader) Read([]byte) (int, error) { panic("stream failed") }

func TestParseFluxDiscardsPartialResultsOnPanic(t *testing.T) {
	const first = "apiVersion: kustomize.toolkit.fluxcd.io/v1\nkind: Kustomization\nspec:\n  path: ./apps\n"
	if f := mustParseFlux(t, first); len(f.Refs) != 1 || f.Refs[0].Value != "./apps" {
		t.Fatalf("expected a reference in the first document: %+v", f)
	}
	// Let the decoder consume a full document and start the next before
	// failing when it requests the rest of the stream.
	src := []byte(first + "---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\n")
	f, err := parseFlux(src, func(r io.Reader) *yaml.Decoder {
		return yaml.NewDecoder(io.MultiReader(r, panicReader{}))
	})
	if f != nil || err == nil || err.Error() != "yaml parser panic: stream failed" {
		t.Fatalf("got file=%+v, err=%v", f, err)
	}
}
