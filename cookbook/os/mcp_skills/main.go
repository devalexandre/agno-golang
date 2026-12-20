// MCP skills: publish skills through our MCP server and use them in an agent
// connected to that server (extension io.modelcontextprotocol/skills).
//
// What it shows
//   - mcpserver.Config.Skills publishes the active skills of a folder
//   - MCPTool.Skills loads the skills of a server, named "<server>:<skill>"
//   - WithSkillApproval decides which remote skills may be loaded
//   - files are fetched only when needed and checked against their digest
//   - with a model, an agent that loads the skill and follows it
//
// In an AgentOS, set the same Config in AgentOSOptions.Protocols.MCP.
//
// Try it
//
//	go run ./cookbook/os/mcp_skills                             # no model needed
//	OLLAMA_MODEL=llama3.2:latest go run ./cookbook/os/mcp_skills # with an agent
//	SERVE=1 go run ./cookbook/os/mcp_skills                     # keep serving
package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"

	"github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/models/ollama"
	"github.com/devalexandre/agno-golang/agno/os/mcpserver"
	"github.com/devalexandre/agno-golang/agno/skill"
	"github.com/devalexandre/agno-golang/agno/tools/mcp"
	"github.com/modelcontextprotocol/go-sdk/extensions/skills"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	ctx := context.Background()

	// --- Server: publish the skills of a folder ---
	_, file, _, _ := runtime.Caller(0)
	local, err := skill.NewSkills(skill.NewLocalSkills(filepath.Join(filepath.Dir(file), "skills")))
	if err != nil {
		log.Fatal(err)
	}
	server, err := mcpserver.New(nil, &mcpserver.Config{
		Name:   "billing",
		Skills: local,
		// Stateless serves MCP 2026-07-28, the version the extension was written for.
		Stateless: true,
	})
	if err != nil {
		log.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	go func() { log.Fatal(http.Serve(listener, server)) }()
	endpoint := "http://" + listener.Addr().String() + "/mcp"
	fmt.Println("MCP endpoint:", endpoint)

	// --- Client: load the skills of that server ---
	billing, err := mcp.NewMCPToolWithTransport("billing", &sdk.StreamableClientTransport{Endpoint: endpoint})
	if err != nil {
		log.Fatal(err)
	}
	if err := billing.Connect(ctx); err != nil {
		log.Fatal(err)
	}
	defer billing.Close()

	loader := billing.Skills(mcp.WithSkillApproval(func(entry *skills.Skill) bool {
		files, _ := entry.Resources.List()
		for _, f := range files {
			fmt.Printf("  %s (%d bytes, %s...)\n", f.URI, f.Size, f.Digest[:19])
		}
		return true // ask the user here, and store the digests with the answer
	}))
	remote, err := loader.Load()
	if err != nil {
		log.Fatal(err)
	}
	for _, sk := range remote {
		fmt.Printf("\n%s: %s\n", sk.Name, sk.Description)
		policy, err := sk.Remote.ReadFile(ctx, "references/policy.md")
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(policy)
	}

	// --- Agent: use the remote skill ---
	if id := os.Getenv("OLLAMA_MODEL"); id != "" {
		host := os.Getenv("OLLAMA_HOST")
		if host == "" {
			host = "http://localhost:11434"
		}
		model, err := ollama.NewOllamaChat(models.WithID(id), models.WithBaseURL(host))
		if err != nil {
			log.Fatal(err)
		}
		assistant, err := agent.NewAgent(agent.AgentConfig{
			Context:            ctx,
			Name:               "Support",
			Model:              model,
			CustomSkillsLoader: loader,
			SkillsToUse:        []string{"billing:refunds"},
			Instructions:       "Use the billing:refunds skill, including its policy reference, to decide refunds.",
		})
		if err != nil {
			log.Fatal(err)
		}
		run, err := assistant.Run("A customer bought a 450 dollar chair 10 days ago and wants a refund. What is the decision?")
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println("\nAgent:", run.TextContent)
	}

	if os.Getenv("SERVE") != "" {
		select {}
	}
}
