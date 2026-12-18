package contract_test

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"berimbau/internal/contract"
)

// The Old benchmarks are the plain os.Open/os.ReadFile reads the contract readers used
// before openRegular: the baseline for BenchmarkReadMeta and BenchmarkReadExit.

func BenchmarkOldReadExit(b *testing.B) {
	dir := b.TempDir()
	contract.WriteExit(dir, contract.Exit{})
	b.ReportAllocs()
	for b.Loop() {
		raw, _ := os.ReadFile(filepath.Join(dir, contract.ExitFile))
		var e contract.Exit
		json.Unmarshal(raw, &e)
	}
}

func BenchmarkOldReadMeta(b *testing.B) {
	dir := b.TempDir()
	os.WriteFile(filepath.Join(dir, contract.MetaFile), []byte(`{"resume_token":"t","text":{"summary":"S"}}`), 0o644)
	b.ReportAllocs()
	for b.Loop() {
		f, _ := os.Open(filepath.Join(dir, contract.MetaFile))
		raw, _ := io.ReadAll(io.LimitReader(f, contract.MaxMeta+1))
		f.Close()
		var m contract.Meta
		json.Unmarshal(raw, &m)
	}
}
