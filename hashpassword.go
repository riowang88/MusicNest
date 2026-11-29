package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/liuran001/MusicBot-Go/bot/web"
)

// runHashPassword reads one password line from r and prints its bcrypt hash
// for AdminPasswordHash. The password is read from stdin rather than a flag
// so it never lands in shell history or the process list.
func runHashPassword(r io.Reader, out, prompt io.Writer) error {
	fmt.Fprint(prompt, "Password (input is echoed; pipe it in to avoid that): ")
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil && err != io.EOF {
		return err
	}
	password := strings.TrimRight(line, "\r\n")
	if password == "" {
		return fmt.Errorf("empty password")
	}
	hash, err := web.HashPassword(password)
	if err != nil {
		return err
	}
	fmt.Fprintln(prompt)
	fmt.Fprintln(out, hash)
	return nil
}

func hashPasswordMain() {
	if err := runHashPassword(os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "hash-password: %v\n", err)
		os.Exit(1)
	}
}
