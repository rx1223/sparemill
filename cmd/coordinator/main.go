package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/rx1223/sparemill/internal/apps"
	"github.com/rx1223/sparemill/internal/cli"
	"github.com/rx1223/sparemill/internal/localui"
)

func main() {
	if err := localui.Run("coordinator", "127.0.0.1:8786", apps.Coordinator); err != nil {
		if !errors.Is(err, cli.ErrReported) {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
}
