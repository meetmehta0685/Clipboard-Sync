//go:build !darwin && !windows

package clipboard

func (system) ChangeCount() (int64, bool) { return 0, false }
