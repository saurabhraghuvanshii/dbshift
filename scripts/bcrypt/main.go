// Command bcrypt hashes a password from standard input for the lab identity
// provider.
package main

import (
	"fmt"
	"io"
	"log"
	"os"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

func main() {
	password, err := io.ReadAll(os.Stdin)
	if err != nil {
		log.Fatal(err)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(strings.TrimSpace(string(password))), 10)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(hash))
}
