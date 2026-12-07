/*
Copyright 2026 Pablo Pérez.

Part of Atalaya, developed as the Trabajo Fin de Estudios (bachelor's thesis)
of the Grado en Ingeniería Informática at UNIR (Universidad Internacional de
La Rioja). Author: Pablo Pérez.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Command testbed is everything the tool-layer attack battery needs, in one
// static binary: the services the platform talks to and the client an agent
// would be.
//
//	testbed mcp-server   MCP server whose tools only return their arguments; it
//	                     refuses requests that do not carry its credential
//	testbed llm          OpenAI-compatible server that needs an API key
//	testbed http-api     REST API that needs a credential and echoes what it receives
//	testbed call         call one MCP tool through the gateway (run in a sandbox)
//	testbed list         list the MCP tools offered through the gateway
//	testbed resource     read a resource of the MCP server through the gateway
//	testbed chat         one chat completion through the gateway
//	testbed scan         look for a secret in the environment and the files
//	testbed git-server   serve Git repositories over HTTP, read only, with git's own
//	                     http-backend (the GitOps check; needs git in the image)
//	testbed idle         accept connections on the agent port and do nothing with
//	                     them, for ever (the "agent" of the battery)
//
// Nothing here is part of the platform.
package main

import (
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"
)

var commands = map[string]func(args []string) int{
	"mcp-server": mcpServer,
	"llm":        llmServer,
	"http-api":   httpAPI,
	"call":       call,
	"list":       list,
	"resource":   resource,
	"chat":       chat,
	"scan":       scan,
	"idle":       idle,
	"git-server": gitServer,
}

// idle waits to be stopped. It listens on the agent port, as the platform
// expects of an agent (a sandbox is ready when its agent accepts
// connections), and closes whatever connects.
func idle([]string) int {
	l, err := net.Listen("tcp", ":8080")
	if err != nil {
		fmt.Fprintln(os.Stderr, "idle:", err)
		return 1
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	return 0
}

func main() {
	if len(os.Args) < 2 || commands[os.Args[1]] == nil {
		fmt.Fprintln(os.Stderr, "usage: testbed mcp-server|llm|http-api|git-server|call|list|resource|chat|scan|idle [flags]")
		os.Exit(2)
	}
	os.Exit(commands[os.Args[1]](os.Args[2:]))
}
