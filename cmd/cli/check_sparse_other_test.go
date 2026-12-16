//go:build integration && !unix && !windows

package main

import (
	"errors"
	"os"
)

func makeSparse(*os.File) error { return errors.New("sparse files unsupported on this platform") }

func checkSparse(*os.File, int64) error { return nil }
