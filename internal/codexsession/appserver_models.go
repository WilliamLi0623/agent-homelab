package codexsession

import (
	"context"
	"errors"
)

// AppServerModel is one entry of the App Server's model/list.
type AppServerModel struct {
	ID                        string
	Model                     string
	IsDefault                 bool
	DefaultReasoningEffort    string
	SupportedReasoningEfforts []string
}

type appServerModelEntry struct {
	ID                        string `json:"id"`
	Model                     string `json:"model"`
	IsDefault                 bool   `json:"isDefault"`
	DefaultReasoningEffort    string `json:"defaultReasoningEffort"`
	SupportedReasoningEfforts []struct {
		ReasoningEffort string `json:"reasoningEffort"`
	} `json:"supportedReasoningEfforts"`
}

const modelListPages = 10

// DefaultModel returns the model the App Server marks as its default.
func (c *AppServerClient) DefaultModel(ctx context.Context) (AppServerModel, error) {
	if err := c.Initialize(ctx); err != nil {
		return AppServerModel{}, err
	}
	cursor := ""
	for page := 0; page < modelListPages; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var response struct {
			Data       []appServerModelEntry `json:"data"`
			NextCursor *string               `json:"nextCursor"`
		}
		if err := c.protocol.Call(ctx, "model/list", params, &response); err != nil {
			return AppServerModel{}, err
		}
		for _, entry := range response.Data {
			if !entry.IsDefault {
				continue
			}
			model := AppServerModel{ID: entry.ID, Model: entry.Model, IsDefault: true, DefaultReasoningEffort: entry.DefaultReasoningEffort}
			if model.Model == "" {
				model.Model = entry.ID
			}
			for _, effort := range entry.SupportedReasoningEfforts {
				model.SupportedReasoningEfforts = append(model.SupportedReasoningEfforts, effort.ReasoningEffort)
			}
			if model.Model == "" {
				return AppServerModel{}, errors.New("App Server returned a default model without a name")
			}
			return model, nil
		}
		if response.NextCursor == nil || *response.NextCursor == "" {
			break
		}
		cursor = *response.NextCursor
	}
	return AppServerModel{}, errors.New("App Server reported no default model")
}
