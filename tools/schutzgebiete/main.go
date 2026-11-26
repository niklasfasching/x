package main

import (
	"fmt"
	"log"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "verordnungen":
		if err := verordnungen("data/verordnungen"); err != nil {
			log.Fatal(err)
		}
	case "areas":
		if err := protectedAreas("data/areas"); err != nil {
			log.Fatal(err)
		}
	case "kml":
		if err := KML("data/verordnungen", "data/areas", "data/out.kml"); err != nil {
			log.Fatal(err)
		}
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: schutzgebiete {areas|verordnungen|kml}")
	os.Exit(2)
}
