package main

import (
	"context"

	"github.com/wailsapp/wails/v3/pkg/application"
	"tongpin.local/lan/internal/desktop/files"
)

func fileDialogs(ctx context.Context) files.Dialogs {
	return files.Dialogs{
		Pick: func(images bool) ([]string, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			app := application.Get()
			dialog := app.Dialog.OpenFile().AttachToWindow(app.Window.Current()).SetTitle("选择附件")
			if images {
				dialog.SetTitle("选择图片").AddFilter("图片", "*.png;*.jpg;*.jpeg;*.gif;*.webp")
			}
			paths, err := dialog.PromptForMultipleSelection()
			if cancelledDialog(err) {
				return nil, nil
			}
			return paths, err
		},
		Save: func(name string) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			app := application.Get()
			dialog := app.Dialog.SaveFile().AttachToWindow(app.Window.Current()).SetFilename(name)
			path, err := dialog.PromptForSingleSelection()
			if cancelledDialog(err) {
				return "", nil
			}
			return path, err
		},
	}
}

// Wails v3.1.0 returns this sentinel from its internal Windows dialog package.
func cancelledDialog(err error) bool {
	return err != nil && err.Error() == "cancelled by user"
}
