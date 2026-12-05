package winvm

import (
	"context"
	"errors"
	"testing"
)

func TestISOMountDismountsOnlyNewAttachments(t *testing.T) {
	readErr := errors.New("fixture read failed")
	for _, tc := range []struct {
		out      string
		read     bool
		dismount bool
	}{
		{out: "false", dismount: true},
		{out: "false ?", dismount: true},
		{out: "true"},
		{out: "true ?"},
		{out: "false X", read: true, dismount: true},
		{out: "true X", read: true},
		{out: "invalid X"},
	} {
		t.Run(tc.out, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			read, dismounted := false, false
			_, err := withMountedISO(ctx, func(context.Context) (string, error) {
				cancel()
				return tc.out, nil
			}, func(cleanup context.Context) {
				dismounted = true
				if cleanup.Err() != nil {
					t.Error("cleanup inherited the cancelled mount context")
				}
			}, func(letter string) ([]WIMImage, error) {
				read = true
				if letter != "X" {
					t.Errorf("read drive %q; want X", letter)
				}
				return nil, readErr
			})
			if err == nil || errors.Is(err, readErr) != tc.read || read != tc.read || dismounted != tc.dismount {
				t.Errorf("read = %t, dismounted = %t, err = %v; want read %t, dismounted %t and an error", read, dismounted, err, tc.read, tc.dismount)
			}
		})
	}
}
