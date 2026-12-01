//go:build !unix

package cli

import "os"

func keepOwner(*os.File, os.FileInfo) {}
