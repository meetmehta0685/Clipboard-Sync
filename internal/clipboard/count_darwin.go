package clipboard

import "github.com/ebitengine/purego/objc"

var (
	generalPasteboard = objc.RegisterName("generalPasteboard")
	changeCount       = objc.RegisterName("changeCount")
)

func (system) ChangeCount() (int64, bool) {
	pasteboard := objc.ID(objc.GetClass("NSPasteboard")).Send(generalPasteboard)
	return objc.Send[int64](pasteboard, changeCount), true
}
