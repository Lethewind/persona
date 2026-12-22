package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type runTaskArgs struct {
	Goal            string `json:"goal"`
	ConversationID  string `json:"conversation_id,omitempty"`
	Conversation    string `json:"conversation,omitempty"`
	RequestID       string `json:"request_id,omitempty"`
	Device          string `json:"device,omitempty"`
	MaxSteps        *int   `json:"max_steps,omitempty"`
	ClipboardSHA256 string `json:"clipboard_sha256,omitempty"`
	ClipboardNonce  string `json:"clipboard_nonce,omitempty"`
}

func (in *runTaskArgs) normalize() error {
	goal, err := validTextInput(in.Goal, "goal", maxGoalChars)
	if err != nil {
		return err
	}
	if err := rejectAppURIScheme(goal, "goal"); err != nil {
		return err
	}
	in.Goal = goal
	convID := strings.TrimSpace(in.ConversationID)
	convAlias := strings.TrimSpace(in.Conversation)
	if convID != "" && convAlias != "" && convID != convAlias {
		return fmt.Errorf("%w: conversation_id and conversation must match when both are provided", errInvalidArgument)
	}
	if convID == "" {
		convID = convAlias
	}
	if convID != "" {
		if err := validConversationID(convID); err != nil {
			return err
		}
	}
	in.ConversationID = convID
	in.Conversation = ""
	reqID := strings.TrimSpace(in.RequestID)
	if reqID != "" {
		if err := validRequestUUID(reqID); err != nil {
			return err
		}
	}
	in.RequestID = reqID
	devSel, err := validDeviceSelector(in.Device)
	if err != nil {
		return err
	}
	in.Device = devSel
	if in.MaxSteps != nil {
		if *in.MaxSteps < minTaskMaxSteps || *in.MaxSteps > maxTaskMaxSteps {
			return fmt.Errorf("%w: max_steps must be between %d and %d", errInvalidArgument, minTaskMaxSteps, maxTaskMaxSteps)
		}
	}
	proof, err := normalizeClipboardProof(in.ClipboardSHA256)
	if err != nil {
		return err
	}
	in.ClipboardSHA256 = proof
	nonce, err := normalizeClipboardNonce(in.ClipboardNonce)
	if err != nil {
		return err
	}
	in.ClipboardNonce = nonce
	return nil
}

type taskTextArgs struct {
	TaskID string `json:"task_id"`
	Text   string `json:"text"`
	Device string `json:"device,omitempty"`
}

type cancelTaskArgs struct {
	TaskID string `json:"task_id"`
	Device string `json:"device,omitempty"`
}

const approvalWindowNotice = "Approve promptly (within ~2-3 min): some MCP clients time out before Persona's 15-min approval card expires. If tapped late after a timeout, check personaphone_list_tasks before retrying to avoid duplicate runs. / 请尽量在 2–3 分钟内确认：部分 MCP 客户端会先于 15 分钟审批卡超时；若超时后才点击允许，请先查 personaphone_list_tasks 确认任务状态，避免重复派发。"

func mapWriteContextError(name string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return fmt.Errorf(
			"%s did not complete before caller timeout/cancellation (%w): if an approval card was approved late after an MCP client timeout (~3 min vs 15-min card TTL), inspect personaphone_list_tasks or personaphone_task_status before retrying to confirm whether the task already ran",
			name, err,
		)
	}
	return err
}

func isWriteTool(name string) bool {
	switch name {
	case "personaphone_run_task", "personaphone_answer", "personaphone_steer_task", "personaphone_cancel_task":
		return true
	default:
		return false
	}
}

func (a *app) resolveActionTaskDevice(ctx context.Context, st appConfig, rawDevice, taskID string) (deviceEntry, error) {
	dev, _, err := a.resolveDevice(ctx, rawDevice, false)
	if err == nil {
		return dev, nil
	}
	if st.runner != nil {
		if mt := st.runner.findBySelector("", rawDevice, taskID); mt != nil {
			return deviceEntry{
				id:     mt.deviceID,
				name:   firstNonEmpty(mt.deviceName, mt.deviceID),
				model:  mt.deviceModel,
				online: false,
			}, nil
		}
	}
	return deviceEntry{}, err
}

func (a *app) describeAction(ctx context.Context, name string, raw json.RawMessage) (map[string]any, error) {
	st := a.snapshot()
	var summary string
	switch name {
	case "personaphone_run_task":
		var in runTaskArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := in.normalize(); err != nil {
			return nil, err
		}
		dev, err := a.resolveControllableDevice(ctx, in.Device)
		if err != nil {
			return nil, err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "[%s] Dispatch Persona Phone task:\n\n%s", dev.confirmLabel(), in.Goal)
		if in.ConversationID != "" {
			fmt.Fprintf(&b, "\n\nConversation: %s", in.ConversationID)
		}
		if in.RequestID != "" {
			fmt.Fprintf(&b, "\nRequest ID: %s", in.RequestID)
		}
		if in.MaxSteps != nil {
			fmt.Fprintf(&b, "\nMax steps: %d", *in.MaxSteps)
		}
		if in.ClipboardSHA256 != "" {
			fmt.Fprintf(&b, "\nVerified clipboard proof: sha256:%s… (paste only into non-sensitive fields)", clipText(in.ClipboardSHA256, 16))
		}
		b.WriteString("\n\nPhone-side safety switches (OTP auto-login / real payment gate) and biometric/slider CAPTCHA gates remain enforced on the phone.")
		summary = b.String()

	case "personaphone_answer":
		var in taskTextArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		id := strings.TrimSpace(in.TaskID)
		if err := validTaskID(id); err != nil {
			return nil, err
		}
		text, err := validTextInput(in.Text, "text", maxAnswerChars)
		if err != nil {
			return nil, err
		}
		dev, err := a.resolveActionTaskDevice(ctx, st, in.Device, id)
		if err != nil {
			return nil, err
		}
		summary = fmt.Sprintf("[%s] Answer open question for task %s:\n\n%s", dev.confirmLabel(), id, text)

	case "personaphone_steer_task":
		var in taskTextArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		id := strings.TrimSpace(in.TaskID)
		if err := validTaskID(id); err != nil {
			return nil, err
		}
		text, err := validTextInput(in.Text, "text", maxSteerChars)
		if err != nil {
			return nil, err
		}
		if err := rejectAppURIScheme(text, "text"); err != nil {
			return nil, err
		}
		dev, err := a.resolveActionTaskDevice(ctx, st, in.Device, id)
		if err != nil {
			return nil, err
		}
		summary = fmt.Sprintf("[%s] Send follow-up instruction to running task %s:\n\n%s", dev.confirmLabel(), id, text)

	case "personaphone_cancel_task":
		var in cancelTaskArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		id := strings.TrimSpace(in.TaskID)
		if err := validTaskID(id); err != nil {
			return nil, err
		}
		dev, err := a.resolveActionTaskDevice(ctx, st, in.Device, id)
		if err != nil {
			return nil, err
		}
		summary = fmt.Sprintf("[%s] Cancel Persona Phone task %s", dev.confirmLabel(), id)

	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}
	summary += "\n\n" + approvalWindowNotice
	return map[string]any{
		"action":  map[string]any{"name": name, "visible": "owner"},
		"summary": summary,
	}, nil
}

type preparedWrite struct {
	dev       deviceEntry
	canonical any
	exec      func(context.Context) (string, error)
}

func (a *app) prepareWrite(ctx context.Context, st appConfig, name string, raw json.RawMessage) (preparedWrite, error) {
	switch name {
	case "personaphone_run_task":
		var in runTaskArgs
		if err := decode(raw, &in); err != nil {
			return preparedWrite{}, err
		}
		if err := in.normalize(); err != nil {
			return preparedWrite{}, err
		}
		res, err := a.resolveControllableDeviceWithMeta(ctx, in.Device)
		if err != nil {
			return preparedWrite{}, err
		}
		dev := res.device
		canonical := runTaskArgs{Goal: in.Goal, ConversationID: in.ConversationID, RequestID: in.RequestID, MaxSteps: in.MaxSteps, ClipboardSHA256: in.ClipboardSHA256, ClipboardNonce: in.ClipboardNonce}
		reqMaxSteps := 0
		if in.MaxSteps != nil {
			reqMaxSteps = *in.MaxSteps
		}
		return preparedWrite{
			dev:       dev,
			canonical: canonical,
			exec: func(execCtx context.Context) (string, error) {
				if st.runner == nil || st.hub == nil || st.bridge == nil {
					return "", errors.New("Persona Hub bridge is unavailable")
				}
				originConvID := originConversationIDFrom(execCtx)
				if originConvID == "" {
					originConvID = originConversationIDFrom(ctx)
				}
				task, err := st.runner.startWithVerifiedClipboard(dev, st.hub, st.bridge, in.Goal, in.ConversationID, in.RequestID, originConvID, reqMaxSteps, in.ClipboardSHA256, in.ClipboardNonce, a.recordDevice)
				if err != nil {
					return "", err
				}
				var b strings.Builder
				fmt.Fprintf(&b, "Started Persona Phone task %s on %s (status: %s, model_mode: hub_proxy)\n", task.TaskID, dev.label(), task.Status)
				if res.defaultFallbackNote != "" {
					fmt.Fprintf(&b, "Routing note: %s\n", res.defaultFallbackNote)
				}
				if task.Conversation != "" {
					fmt.Fprintf(&b, "Conversation: %s\n", task.Conversation)
				}
				b.WriteString("Using Persona Hub encrypted bridge and model configuration (no 8766 port, Bearer token, or phone API key needed). Follow up with personaphone_wait_task(timeout_s=25). Phone safety switches and biometric/slider gates remain enforced on the phone.\n")
				return b.String(), nil
			},
		}, nil

	case "personaphone_answer":
		var in taskTextArgs
		if err := decode(raw, &in); err != nil {
			return preparedWrite{}, err
		}
		id := strings.TrimSpace(in.TaskID)
		if err := validTaskID(id); err != nil {
			return preparedWrite{}, err
		}
		text, err := validTextInput(in.Text, "text", maxAnswerChars)
		if err != nil {
			return preparedWrite{}, err
		}
		dev, err := a.resolveActionTaskDevice(ctx, st, in.Device, id)
		if err != nil {
			return preparedWrite{}, err
		}
		return preparedWrite{
			dev:       dev,
			canonical: taskTextArgs{TaskID: id, Text: text},
			exec: func(_ context.Context) (string, error) {
				if st.runner == nil {
					return "", errNotFound
				}
				res, ok, err := st.runner.answer(dev.id, id, text)
				if !ok {
					return "", fmt.Errorf("%w: task %s", errNotFound, id)
				}
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("Answer submitted for task %s on %s (accepted: %t). Continue with personaphone_wait_task.\n", res.TaskID, dev.label(), res.Accepted), nil
			},
		}, nil

	case "personaphone_steer_task":
		var in taskTextArgs
		if err := decode(raw, &in); err != nil {
			return preparedWrite{}, err
		}
		id := strings.TrimSpace(in.TaskID)
		if err := validTaskID(id); err != nil {
			return preparedWrite{}, err
		}
		text, err := validTextInput(in.Text, "text", maxSteerChars)
		if err != nil {
			return preparedWrite{}, err
		}
		if err := rejectAppURIScheme(text, "text"); err != nil {
			return preparedWrite{}, err
		}
		dev, err := a.resolveActionTaskDevice(ctx, st, in.Device, id)
		if err != nil {
			return preparedWrite{}, err
		}
		return preparedWrite{
			dev:       dev,
			canonical: taskTextArgs{TaskID: id, Text: text},
			exec: func(_ context.Context) (string, error) {
				if st.runner == nil {
					return "", errNotFound
				}
				res, ok, err := st.runner.steer(dev.id, id, text)
				if !ok {
					return "", fmt.Errorf("%w: task %s", errNotFound, id)
				}
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("Follow-up instruction queued for task %s on %s (message_id: %s, accepted: %t). Check steers in personaphone_task_status.\n",
					res.TaskID, dev.label(), res.MessageID, res.Accepted), nil
			},
		}, nil

	case "personaphone_cancel_task":
		var in cancelTaskArgs
		if err := decode(raw, &in); err != nil {
			return preparedWrite{}, err
		}
		id := strings.TrimSpace(in.TaskID)
		if err := validTaskID(id); err != nil {
			return preparedWrite{}, err
		}
		dev, err := a.resolveActionTaskDevice(ctx, st, in.Device, id)
		if err != nil {
			return preparedWrite{}, err
		}
		return preparedWrite{
			dev:       dev,
			canonical: cancelTaskArgs{TaskID: id},
			exec: func(_ context.Context) (string, error) {
				if st.runner == nil {
					return "", errNotFound
				}
				res, ok, err := st.runner.cancel(dev.id, id)
				if !ok {
					return "", fmt.Errorf("%w: task %s", errNotFound, id)
				}
				if err != nil {
					return "", err
				}
				if res.Accepted {
					return fmt.Sprintf("Cancellation requested for task %s on %s (accepted: true). Poll personaphone_task_status until cancelled.\n", res.TaskID, dev.label()), nil
				}
				return fmt.Sprintf("Task %s on %s was already finished (accepted: false, status: %s).\n", res.TaskID, dev.label(), res.Status), nil
			},
		}, nil

	default:
		return preparedWrite{}, fmt.Errorf("unknown action %q", name)
	}
}

func (a *app) callWriteTool(ctx context.Context, name string, raw json.RawMessage) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	st := a.snapshot()
	pw, err := a.prepareWrite(ctx, st, name, raw)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	text, err := pw.exec(ctx)
	if err != nil {
		return "", err
	}
	if st.hub != nil {
		_ = st.hub.Invalidate(pageUI)
	}
	return text, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	st := a.snapshot()
	pw, err := a.prepareWrite(ctx, st, name, raw)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	keyData, err := json.Marshal(struct {
		DeviceID string `json:"device_id"`
		Action   string `json:"action"`
		Args     any    `json:"args"`
	}{DeviceID: pw.dev.id, Action: name, Args: pw.canonical})
	if err != nil {
		return nil, err
	}
	text, err := st.receipts.commit(receiptKey(pw.dev.id, requestID), string(keyData), func() (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return pw.exec(ctx)
	})
	if err != nil {
		return nil, err
	}
	if st.hub != nil {
		_ = st.hub.Invalidate(pageUI)
	}
	return map[string]any{"text": text}, nil
}
