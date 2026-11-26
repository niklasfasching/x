CFLAGS = -O2

gemma.so: gemma.c
	$(CC) $(CFLAGS) -fPIC -shared -o $@ $< -lm

test: gemma.so
	GEMMA_MODEL=gemma.model python3 test.py

cli: gemma.so
	GEMMA_MODEL=gemma.model sqlite3 -cmd ".load ./gemma"

.PHONY: test cli
