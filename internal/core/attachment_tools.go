package gent

// StoreToolFiles secures the returned content before the tool chain saves either its original
// diagnostic or its prepared reply. A handled tool failure can also return diagnostic files.
func StoreToolFiles(
	execCtx *ExecutionContext, response *ToolExecutionResponse,
) (*ToolExecutionResponse, error) {
	return execCtx.attachments(false).toolExecution(response)
}

func (p *attachmentPass) toolExecution(r *ToolExecutionResponse) (*ToolExecutionResponse, error) {
	if r == nil {
		return nil, nil
	}
	parts, changed, err := p.parts(r.Parts)
	if err != nil || !changed {
		return r, err
	}
	copy := *r
	copy.Parts = parts
	return &copy, nil
}

func (p *attachmentPass) toolRecovery(r *ToolRecoveryResponse) (*ToolRecoveryResponse, error) {
	if r == nil {
		return nil, nil
	}
	execution, err := p.toolExecution(r.Execution)
	if err != nil {
		return nil, err
	}
	parts, changed, err := p.parts(r.Parts)
	if err != nil || !changed && execution == r.Execution {
		return r, err
	}
	copy := *r
	copy.Execution, copy.Parts = execution, parts
	return &copy, nil
}

// ReadToolFile gives the script fresh, verified bytes. A script can edit its byte array.
// The model and accepted records must still refer to the file returned by the inner tool.
func ReadToolFile(execCtx *ExecutionContext, ref *AttachmentRef) ([]byte, error) {
	pass := execCtx.attachments(true)
	if err := pass.check(ref); err != nil {
		return nil, err
	}
	return ref.read(pass.ctx, pass.store, true)
}

// ProgramToolReply supplies the model-facing bytes for a single test call. Keep the
// accepted record untouched for inspection and replay.
func ProgramToolReply(execCtx *ExecutionContext, reply *ModelToolCallResponse) (
	*ModelToolCallResponse, error,
) {
	part, _, err := execCtx.attachments(true).part(reply)
	if err != nil {
		return nil, err
	}
	return part.(*ModelToolCallResponse), nil
}
