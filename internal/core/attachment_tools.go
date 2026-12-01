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

// ProgramToolResults supplies ordinary byte parts to executing programmatic tools. Keep the
// accepted records untouched so inspection and replay can use the same replies without I/O.
func ProgramToolResults(execCtx *ExecutionContext, records []*ToolCallRecord) (
	[]*ToolCallRecord, error,
) {
	files := execCtx.attachments(true)
	values, _, err := projectItems(records, func(record *ToolCallRecord) (
		*ToolCallRecord, bool, error,
	) {
		part, changed, err := files.part(record.Response())
		if err != nil || !changed {
			return record, false, err
		}
		copy := *record
		copy.data.Response = part.(*ModelToolCallResponse)
		return &copy, true, nil
	})
	return values, err
}
