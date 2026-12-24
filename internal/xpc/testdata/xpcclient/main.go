// Command xpcclient connects to a Mach service whose server satisfies a code
// requirement, sends a line and prints the reply, or ERR and the error. The
// darwin tests sign copies of it.
package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"time"

	sqlitemcp "github.com/bendrucker/sqlite-mcp/examples/clients/go"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := sqlitemcp.DialXPC(ctx, os.Args[1], os.Args[2])
	if err != nil {
		fmt.Println("ERR", err)
		return
	}
	defer conn.Close()
	fmt.Fprintln(conn, "hello")
	reply, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		fmt.Println("ERR", err)
		return
	}
	fmt.Print(reply)
}
