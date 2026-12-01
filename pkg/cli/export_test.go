package cli

import "context"

// SetJobRecordsForTest replaces the object store of the job records and
// returns the function that restores it.
func SetJobRecordsForTest(r jobRecordReader) (restore func()) {
	prev := openJobRecords
	openJobRecords = func(context.Context) (jobRecordReader, error) { return r, nil }
	return func() { openJobRecords = prev }
}
