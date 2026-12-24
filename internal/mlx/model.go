package mlx

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"earshot/internal/download"
)

const (
	DefaultModel = "large-v3-turbo"
	modelSource  = "https://huggingface.co/mlx-community/whisper-large-v3-turbo/resolve/a4aaeec0636e6fef84abdcbe3544cb2bf7e9f6fb/"
)

// ModelFiles are the pinned files of the default model.
var ModelFiles = []download.Asset{
	{Name: "config.json", URL: modelSource + "config.json", Size: 268,
		SHA256: "b34fc29e4e11e0a25e812775dd67f4dd16fc2c8eb43d28ae25ff7d660ecb6379"},
	{Name: "weights.safetensors", URL: modelSource + "weights.safetensors", Size: 1613977612,
		SHA256: "951ed3fc1203e6a62467abb2144a96ce7eafca8fa77e3704fdb8635ff3e7f8a6"},
}

// Fetch ensures the pinned model is present and returns its local directory.
func Fetch(ctx context.Context, root, model string) (string, error) {
	if model != DefaultModel {
		return "", fmt.Errorf("unsupported model %q (available: %s)", model, DefaultModel)
	}
	dir, err := filepath.Abs(filepath.Join(root, model))
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	for _, asset := range ModelFiles {
		if err := download.Default.Get(ctx, asset, filepath.Join(dir, asset.Name), nil); err != nil {
			return "", fmt.Errorf("%s: %w", asset.Name, err)
		}
	}
	return dir, nil
}
