package delivery

// OnWait sets a function that is called before something waits for a delivery that is
// being moved, or for a request for a merge.
func (e *Engine) OnWait(f func()) { e.waits = f }
