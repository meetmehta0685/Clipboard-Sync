package clipboard

import "syscall"

var getClipboardSequenceNumber = syscall.NewLazyDLL("user32.dll").NewProc("GetClipboardSequenceNumber")

func (system) ChangeCount() (int64, bool) {
	n, _, _ := getClipboardSequenceNumber.Call()
	return int64(n), true
}
