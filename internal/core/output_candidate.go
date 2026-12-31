package gent

// ProcessCandidate keeps output validation, rejection history and acceptance identical
// for a ReAct response and a scripted model answer. The caller checks completion first.
func ProcessCandidate[T any](
	execCtx *ExecutionContext, output Output[T], response *ModelCallResponse,
) (*AgentLoopResult, error) {
	choice := response.Choices[0]
	source := choice.CandidateContent()
	content, err := OutputParts(execCtx, source)
	if err != nil {
		return nil, err
	}
	result, err := output.Process(execCtx, content)
	if err == nil {
		err = result.Validate()
	}
	if err != nil {
		execCtx.PublishOutputValidation(OutputValidationProcess, "", false, nil, err)
		return nil, err
	}
	if !result.Accepted {
		// Save the candidate and steering even if a stage limit has just canceled this run.
		entry := AnswerEntry(choice, response.Info, result.Steering)
		if err := execCtx.AppendRequiredRecord(entry); err != nil {
			return nil, err
		}
		execCtx.PublishOutputValidation(OutputValidationProcess, "", false, result.Steering, nil)
		return &AgentLoopResult{Action: LAContinue}, nil
	}
	execCtx.Stats().ResetGauge(SGRepetitionLoopConsecutive)
	if err := execCtx.AppendRecord(AnswerEntry(choice, response.Info, nil), true); err != nil {
		return nil, err
	}
	delivery := *result
	delivery.Content, _ = deliveryParts(source, result.Content)
	accepted, err := AcceptOutput(execCtx, &delivery, choice.CandidateSource)
	execCtx.PublishOutputValidation(OutputValidationProcess, "", err == nil, nil, err)
	return accepted, err
}

const continuationModel MessageContentMetadataKey = "gent:continuation_model"

// AssistantMessage saves the model identity beside its native items. A summary role can
// select another model, even after recovery when the original binding no longer exists.
func AssistantMessage(choice *ContentChoice, info *GenerationInfo) *MessageContent {
	message := &MessageContent{Role: ChatMessageTypeAI,
		Parts: choice.Parts, Continuation: choice.Continuation}
	if choice.Continuation != nil && info != nil && info.ResponseModel != "" {
		message.SetMetadata(continuationModel, info.ResponseModel)
	}
	return message
}

// AnswerEntry keeps the provider items because feedback can cause another request.
func AnswerEntry(
	choice *ContentChoice, info *GenerationInfo, feedback []ContentPart,
) *HistoryEntry {
	message := AssistantMessage(choice, info)
	entry := &HistoryEntry{Messages: []*MessageContent{message}}
	if len(feedback) > 0 {
		steering := &MessageContent{Role: ChatMessageTypeHuman, Parts: feedback}
		steering.SetMetadata("gent:output_steering", true)
		entry.Messages = append(entry.Messages, steering)
	}
	return entry
}
