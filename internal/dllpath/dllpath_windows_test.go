package dllpath

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// Библиотека, лежащая рядом с exe или в текущей папке, по имени не загружается, а системная загружается.
func TestLibraryNextToExeIsNotLoaded(t *testing.T) {
	const name = "fpm_probe.dll"
	data, err := os.ReadFile(filepath.Join(os.Getenv("SystemRoot"), "System32", "version.dll"))
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	t.Chdir(cwd)
	for _, dir := range []string{filepath.Dir(exe), cwd} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if h, err := syscall.LoadLibrary(name); err == nil {
			_ = syscall.FreeLibrary(h)
			t.Errorf("загружена библиотека из %s", dir)
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	h, err := syscall.LoadLibrary("dwmapi.dll")
	if err != nil {
		t.Fatalf("системная библиотека не загрузилась: %v", err)
	}
	_ = syscall.FreeLibrary(h)
}
