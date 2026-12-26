package models

import (
	"cmp"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/digiogithub/pando/internal/logging"
	"github.com/spf13/viper"
)

const (
	ProviderLocal ModelProvider = "local"

	localModelsPath        = "v1/models"
	lmStudioBetaModelsPath = "api/v0/models"
)

func init() {
	if endpoint := os.Getenv("LOCAL_ENDPOINT"); endpoint != "" {
		localEndpoint, err := url.Parse(endpoint)
		if err != nil {
			logging.Debug("Failed to parse local endpoint",
				"error", err,
				"endpoint", endpoint,
			)
			return
		}

		load := func(url *url.URL, path string) []localModel {
			url.Path = path
			return listLocalModels(url.String())
		}

		models := load(localEndpoint, lmStudioBetaModelsPath)

		if len(models) == 0 {
			models = load(localEndpoint, localModelsPath)
		}

		if len(models) == 0 {
			logging.Debug("No local models found",
				"endpoint", endpoint,
			)
			return
		}

		loadLocalModels(models)

		viper.SetDefault("providers.local.apiKey", "dummy")
		ProviderPopularity[ProviderLocal] = 0
	}
}

type localModelList struct {
	Data []localModel `json:"data"`
}

type localModel struct {
	ID                  string `json:"id"`
	Object              string `json:"object"`
	Type                string `json:"type"`
	Publisher           string `json:"publisher"`
	Arch                string `json:"arch"`
	CompatibilityType   string `json:"compatibility_type"`
	Quantization        string `json:"quantization"`
	State               string `json:"state"`
	MaxContextLength    int64  `json:"max_context_length"`
	LoadedContextLength int64  `json:"loaded_context_length"`
	// Capabilities is reported by recent LM Studio versions ("tool_use", ...).
	Capabilities []string `json:"capabilities"`
}

func listLocalModels(modelsEndpoint string) []localModel {
	client := &http.Client{Timeout: 5 * time.Second}
	res, err := client.Get(modelsEndpoint)
	if err != nil {
		logging.Debug("Failed to list local models",
			"error", err,
			"endpoint", modelsEndpoint,
		)
		return []localModel{}
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		logging.Debug("Failed to list local models",
			"status", res.StatusCode,
			"endpoint", modelsEndpoint,
		)
		return []localModel{}
	}

	var modelList localModelList
	if err = json.NewDecoder(res.Body).Decode(&modelList); err != nil {
		logging.Debug("Failed to list local models",
			"error", err,
			"endpoint", modelsEndpoint,
		)
		return []localModel{}
	}

	var supportedModels []localModel
	for _, model := range modelList.Data {
		if strings.HasSuffix(modelsEndpoint, lmStudioBetaModelsPath) {
			// "vlm" are vision-language models: they chat like "llm" ones.
			if model.Object != "model" || (model.Type != "llm" && model.Type != "vlm") {
				logging.Debug("Skipping unsupported LMStudio model",
					"endpoint", modelsEndpoint,
					"id", model.ID,
					"object", model.Object,
					"type", model.Type,
				)

				continue
			}
		}

		supportedModels = append(supportedModels, model)
	}

	return supportedModels
}

func loadLocalModels(models []localModel) {
	batch := make(map[ModelID]Model, len(models))
	defer func() { SetSupportedModels(batch) }()

	for i, m := range models {
		model := convertLocalModel(m)
		batch[model.ID] = model

		if i == 0 || m.State == "loaded" {
			viper.SetDefault("agents.coder.model", model.ID)
			viper.SetDefault("agents.summarizer.model", model.ID)
			viper.SetDefault("agents.task.model", model.ID)
			viper.SetDefault("agents.title.model", model.ID)
		}
	}
}

func convertLocalModel(model localModel) Model {
	// The loaded context is what the server runs with; an unloaded model is
	// loaded on demand with the server default, so assume a small window
	// rather than its maximum.
	contextWindow := cmp.Or(model.LoadedContextLength, 4096)
	if model.MaxContextLength > 0 && contextWindow > model.MaxContextLength {
		contextWindow = model.MaxContextLength
	}
	return Model{
		ID:            ModelID("local." + model.ID),
		Name:          friendlyModelName(model.ID),
		Provider:      ProviderLocal,
		APIModel:      model.ID,
		ContextWindow: contextWindow,
		// Leave room for the prompt: the whole window as output cap made every
		// request ask for more tokens than could ever fit.
		DefaultMaxTokens:    localMaxOutputTokens(contextWindow),
		CanReason:           localModelCanReason(model.ID),
		SupportsAttachments: model.Type == "vlm",
	}
}

// localMaxOutputTokens is min(16384, window/4), never below 1024.
func localMaxOutputTokens(contextWindow int64) int64 {
	return max(min(int64(16384), contextWindow/4), min(int64(1024), contextWindow/2))
}

// localReasoningMarkers are model-id fragments of open-weight reasoning
// families. Local servers do not report thinking support, so CanReason is
// only set when the id names one of them.
var localReasoningMarkers = []string{
	"deepseek-r1", "-r1-", "qwq", "qwen3", "gpt-oss", "magistral", "phi-4-reasoning",
	"thinking", "reasoning", "glm-4.5", "glm-4.6", "glm-z1", "exaone-deep", "seed-oss",
}

func localModelCanReason(modelID string) bool {
	id := strings.ToLower(modelID)
	if strings.Contains(id, "instruct-2507") {
		return false // Qwen3 2507 instruct variants are non-thinking
	}
	for _, marker := range localReasoningMarkers {
		if strings.Contains(id, marker) {
			return true
		}
	}
	return strings.HasSuffix(id, "-r1")
}

var modelInfoRegex = regexp.MustCompile(`(?i)^([a-z0-9]+)(?:[-_]?([rv]?\d[\.\d]*))?(?:[-_]?([a-z]+))?.*`)

func friendlyModelName(modelID string) string {
	mainID := modelID
	tag := ""

	if slash := strings.LastIndex(mainID, "/"); slash != -1 {
		mainID = mainID[slash+1:]
	}

	if at := strings.Index(modelID, "@"); at != -1 {
		mainID = modelID[:at]
		tag = modelID[at+1:]
	}

	match := modelInfoRegex.FindStringSubmatch(mainID)
	if match == nil {
		return modelID
	}

	capitalize := func(s string) string {
		if s == "" {
			return ""
		}
		runes := []rune(s)
		runes[0] = unicode.ToUpper(runes[0])
		return string(runes)
	}

	family := capitalize(match[1])
	version := ""
	label := ""

	if len(match) > 2 && match[2] != "" {
		version = strings.ToUpper(match[2])
	}

	if len(match) > 3 && match[3] != "" {
		label = capitalize(match[3])
	}

	var parts []string
	if family != "" {
		parts = append(parts, family)
	}
	if version != "" {
		parts = append(parts, version)
	}
	if label != "" {
		parts = append(parts, label)
	}
	if tag != "" {
		parts = append(parts, tag)
	}

	return strings.Join(parts, " ")
}
