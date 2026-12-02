//go:build !linux

package actions

import (
	"context"
	"fmt"
	"os"
)

func (linuxHost) runSiteFiles(context.Context, *os.File, uint32, siteFileRequest) (string, error) {
	return "", fmt.Errorf("the site file worker requires Linux")
}

func SiteFilesWorker() int { return 1 }
