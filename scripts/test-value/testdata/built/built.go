// Command built is a measured command whose test runs the binary it builds.
package main

import "fmt"

func answer() int {
	return 42
}

func main() { fmt.Println(answer()) }
