//go:build !linux

package plugins

// hardMemoryLimit: на Windows лимит задаёт Job Object родителя, на остальных ОС жёсткого лимита нет.
func hardMemoryLimit(uint64) {}
