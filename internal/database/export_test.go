package database

// OnWait tells f each time a caller of Migrate starts to wait for the migration in flight, for the
// tests.
func OnWait(db Database, f func(env string)) {
	d := db.(*databases) //nolint:forcetypeassert // the one implementation
	d.mu.Lock()
	defer d.mu.Unlock()
	d.waiting = f
}
