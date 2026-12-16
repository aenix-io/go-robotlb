package controller

// NewBroadcaster and NewRecorder are newBroadcaster and newRecorder for the
// tests.
var (
	NewBroadcaster = newBroadcaster
	NewRecorder    = newRecorder
)

// NameCount reports the number of names in the UID index.
func (r *ServiceReconciler) NameCount() int {
	r.namesMu.Lock()
	defer r.namesMu.Unlock()

	return len(r.names)
}

// HistoryCount reports the number of per-service history records.
func (r *ServiceReconciler) HistoryCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return len(r.histories)
}
