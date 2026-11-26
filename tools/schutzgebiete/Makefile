.PHONY: refresh test

data/out.kml: data/areas data/verordnungen
	go run *.go kml

refresh:
	go run . areas
	go run . verordnungen

test:
	go test .

data/verordnungen:
	go run *.go verordnungen

data/areas:
	go run *.go areas
