//go:build race

package plugins

// Race-сборка дочернего процесса резервирует много виртуальной памяти (ThreadSanitizer).
const raceEnabled = true
