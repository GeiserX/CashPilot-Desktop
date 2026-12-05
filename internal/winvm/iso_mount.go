package winvm

import (
	"context"
	"fmt"
	"strings"
)

func withMountedISO(ctx context.Context, mount func(context.Context) (string, error), dismount func(context.Context), read func(string) ([]WIMImage, error)) ([]WIMImage, error) {
	out, err := mount(ctx)
	if err != nil {
		return nil, err
	}
	was, letter, ok := strings.Cut(out, " ")
	if was == "false" {
		defer dismount(context.WithoutCancel(ctx))
	}
	if was != "true" && was != "false" {
		return nil, fmt.Errorf("could not determine whether the ISO was already mounted (%q)", out)
	}
	if !ok || len(letter) != 1 || !(letter[0] >= 'A' && letter[0] <= 'Z' || letter[0] >= 'a' && letter[0] <= 'z') {
		return nil, fmt.Errorf("the ISO mounted without a drive letter (%q)", out)
	}
	return read(letter)
}
