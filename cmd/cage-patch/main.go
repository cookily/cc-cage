// cage-patch builds the Windows update patch of a release from an earlier
// one (internal/appupdate/patch), and applies one for a check:
//
//	cage-patch build -old <folder> -new <folder> -from <version> -to <version> -out <file>
//	cage-patch apply -patch <file> -install <folder> -stage <folder> -from <version> -to <version>
//
// The folders are the programs folders of the two releases' installers, as
// 7-Zip extracts them (each with its Cage.install-files.json).
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Lee-xeo/Claude-Cage/internal/appupdate/patch"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	flags := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	oldDir := flags.String("old", "", "programs folder of the earlier release")
	newDir := flags.String("new", "", "programs folder of this release")
	from := flags.String("from", "", "earlier version")
	to := flags.String("to", "", "this version")
	out := flags.String("out", "", "patch file to write")
	file := flags.String("patch", "", "patch file to apply")
	install := flags.String("install", "", "installed folder")
	stage := flags.String("stage", "", "folder to build, must not exist")
	_ = flags.Parse(os.Args[2:])
	if *from == "" || *to == "" {
		usage()
	}
	switch os.Args[1] {
	case "build":
		if *oldDir == "" || *newDir == "" || *out == "" {
			usage()
		}
		f, err := os.Create(*out)
		if err != nil {
			fail(err)
		}
		stats, err := patch.Build(*oldDir, *newDir, *from, *to, f)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(*out)
			fail(err)
		}
		info, _ := os.Stat(*out)
		fmt.Printf("%s: %d files, %d copied, %d patched, %d whole, %d bytes\n", filepath.Base(*out), stats.Files, stats.Copied, stats.Patched, stats.Whole, info.Size())
	case "apply":
		if *file == "" || *install == "" || *stage == "" {
			usage()
		}
		if err := patch.Apply(context.Background(), *file, *install, *stage, *from, *to, nil); err != nil {
			fail(err)
		}
		fmt.Println("staged", *stage)
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: cage-patch build -old DIR -new DIR -from V -to V -out FILE | apply -patch FILE -install DIR -stage DIR -from V -to V")
	os.Exit(2)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "cage-patch:", err)
	os.Exit(1)
}
