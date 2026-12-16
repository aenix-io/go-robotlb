package controller

// NewBroadcaster and NewRecorder are newBroadcaster and newRecorder for the
// tests.
var (
	NewBroadcaster = newBroadcaster
	NewRecorder    = newRecorder
)

// HistoryCount reports the number of per-service history records.
func (r *ServiceReconciler) HistoryCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return len(r.histories)
}
