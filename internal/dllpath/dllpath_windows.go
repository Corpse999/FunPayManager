package dllpath

import "syscall"

const loadLibrarySearchSystem32 = 0x800 // LOAD_LIBRARY_SEARCH_SYSTEM32

// Именно init, а не вызов из main: пакеты Wails загружают DLL уже при своей инициализации. Go инициализирует готовые
// к этому пакеты в порядке путей импорта, а этот пакет зависит только от syscall, поэтому идёт раньше github.com/wailsapp.
// Библиотеки по полному пути (WebView2) загружаются как раньше.
func init() {
	// kernel32.dll уже загружена в любой процесс, подменить её файлом рядом с exe нельзя.
	p := syscall.NewLazyDLL("kernel32.dll").NewProc("SetDefaultDllDirectories")
	if p.Find() == nil { // нет только в Windows старше 8, там не работает и WebView2
		_, _, _ = p.Call(loadLibrarySearchSystem32)
	}
}
