package contract_test

import (
	"os"
	"path/filepath"
	"testing"

	"berimbau/internal/contract"
)

func BenchmarkReadMeta(b *testing.B) {
	dir := b.TempDir()
	if err := os.WriteFile(filepath.Join(dir, contract.MetaFile), []byte(`{"resume_token":"t","text":{"summary":"S"}}`), 0o644); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := contract.ReadMeta(dir); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkReadExit(b *testing.B) {
	dir := b.TempDir()
	if err := contract.WriteExit(dir, contract.Exit{Code: 0}); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := contract.ReadExit(dir); err != nil {
			b.Fatal(err)
		}
	}
}
