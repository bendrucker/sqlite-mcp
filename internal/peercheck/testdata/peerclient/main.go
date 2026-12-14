// Command peerclient connects to a socket, sends a line and prints the reply,
// or ERR and the error. The darwin tests sign copies of it.
package main

import (
	"bufio"
	"fmt"
	"net"
	"os"
)

func main() {
	conn, err := net.Dial("unix", os.Args[1])
	if err != nil {
		fmt.Println("ERR", err)
		return
	}
	defer conn.Close()
	if _, err := fmt.Fprintln(conn, "hello"); err != nil {
		fmt.Println("ERR", err)
		return
	}
	reply, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		fmt.Println("ERR", err)
		return
	}
	fmt.Print(reply)
}
