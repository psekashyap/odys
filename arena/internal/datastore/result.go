package datastore

type OpResult struct {
	Ref   string
	Op    string
	Found *bool
}

type ExecutionResult struct {
	Ops []OpResult
}
