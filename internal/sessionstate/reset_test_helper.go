package sessionstate

// ResetForTest clears capture state (tests only).
func ResetForTest() {
	mu.Lock()
	captureMap = map[uint64]*Buffer{}
	mu.Unlock()
}
