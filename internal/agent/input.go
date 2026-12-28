// Package agent 负责用户输入、结构化动作和 Agent 编排。
package agent

import (
	"encoding/json"
	"fmt"
	"strings"
)

// InputType 表示用户输入类型。
type InputType string

const (
	InputTypeMessage InputType = "message"
	InputTypeAction  InputType = "action"
)

// ActionType 表示结构化用户动作。
type ActionType string

const (
	ActionConfirmRefund ActionType = "confirm_refund"
	ActionCancelRefund  ActionType = "cancel_refund"
)

// UserInput 是 Agent 接收到的统一输入。
type UserInput struct {
	Type          InputType      `json:"type"`
	Text          string         `json:"text,omitempty"`
	Action        ActionType     `json:"action,omitempty"`
	ApplicationID string         `json:"application_id,omitempty"`
	Payload       map[string]any `json:"payload,omitempty"`
}

// NewMessageInput 创建普通文本输入。
func NewMessageInput(text string) UserInput {
	return UserInput{Type: InputTypeMessage, Text: text}
}

// NewActionInput 创建结构化动作输入。
func NewActionInput(action ActionType, applicationID string, payload map[string]any) UserInput {
	return UserInput{
		Type:          InputTypeAction,
		Action:        action,
		ApplicationID: applicationID,
		Payload:       payload,
	}
}

// ParseInput 从 JSON 解析用户输入。
func ParseInput(raw string) (UserInput, error) {
	var input UserInput
	if err := json.Unmarshal([]byte(raw), &input); err != nil {
		return UserInput{}, fmt.Errorf("解析用户输入失败：%w", err)
	}
	if input.Type == "" {
		input.Type = InputTypeMessage
	}
	if input.Type != InputTypeMessage && input.Type != InputTypeAction {
		return UserInput{}, fmt.Errorf("不支持的输入类型：%s", input.Type)
	}
	if input.Type == InputTypeAction {
		if input.Action == "" {
			return UserInput{}, fmt.Errorf("动作输入缺少 action")
		}
		if strings.TrimSpace(input.ApplicationID) == "" {
			return UserInput{}, fmt.Errorf("动作输入缺少 application_id")
		}
	}
	return input, nil
}
