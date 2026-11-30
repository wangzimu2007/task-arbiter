package main

import (
	"fmt"
	"os"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version":
			fmt.Printf("task-arbiter %s\n", core.Version)
			return
		case "serve":
			fmt.Println("serve: 待实现")
			return
		}
	}
	fmt.Printf("task-arbiter %s\n用法: arbiter <serve|version>\n", core.Version)
}
