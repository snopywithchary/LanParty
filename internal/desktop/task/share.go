package task

import (
	"context"
	"path/filepath"
	"strings"
)

// Share uploads ordinary user-selected documents. The generated-reply
// directory's special file names do not apply here.
func Share(ctx context.Context, call Call, text string, files []Attachment) ([]string, error) {
	if len(files) > maxFiles || len(files) == 0 && strings.TrimSpace(text) == "" || sensitive.MatchString(text) {
		return nil, errAnswer
	}
	remaining := maxBytes
	for _, file := range files {
		remaining -= len(file.Data)
		if remaining < 0 || !filepath.IsLocal(file.Name) || filepath.Base(file.Name) != file.Name || file.Name == "." || strings.ContainsAny(file.Name, "/\\:") || strings.TrimSpace(file.Name) == "" || sensitive.MatchString(file.Name) || sensitive.Match(file.Data) {
			return nil, errAnswer
		}
	}
	return upload(ctx, call, files)
}
