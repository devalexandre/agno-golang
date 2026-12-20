# Slack Tool Example

This example demonstrates how to use the comprehensive Slack Tool integration with Agno agents.

## Features

The Slack Tool provides complete integration with Slack's API, including:

### Message Operations
- **slack_sendMessage**: Send messages to channels with support for blocks and attachments
- **slack_sendThreadReply**: Reply to message threads
- **slack_updateMessage**: Update existing messages
- **slack_deleteMessage**: Delete messages

### Channel Operations
- **slack_listChannels**: List all channels in the workspace
- **slack_getChannelInfo**: Get detailed information about a channel
- **slack_getChannelHistory**: Retrieve message history from a channel
- **slack_createChannel**: Create new public or private channels
- **slack_archiveChannel**: Archive channels
- **slack_setChannelTopic**: Set channel topics
- **slack_setChannelPurpose**: Set channel purposes

### User Operations
- **slack_inviteToChannel**: Invite users to channels
- **slack_removeFromChannel**: Remove users from channels
- **slack_getUserInfo**: Get detailed user information
- **slack_listUsers**: List all users in the workspace
- **slack_getUserPresence**: Check user presence status

### File Operations
- **slack_uploadFile**: Upload files to channels
- **slack_listFiles**: List files in the workspace
- **slack_deleteFile**: Delete files

### Reaction Operations
- **slack_addReaction**: Add emoji reactions to messages
- **slack_removeReaction**: Remove emoji reactions from messages
- **slack_getReactions**: Get all reactions for a message

### Search Operations
- **slack_searchMessages**: Search for messages in the workspace
- **slack_searchFiles**: Search for files in the workspace

### Thread Operations
- **slack_getThreadReplies**: Get all replies in a thread

### Pin Operations
- **slack_pinMessage**: Pin messages to channels
- **slack_unpinMessage**: Unpin messages from channels
- **slack_listPins**: List all pinned messages in a channel

## Prerequisites

1. **Slack Bot Token**: You need a Slack Bot Token with appropriate OAuth scopes
2. **Ollama Cloud API Key**: For the AI model

### Creating a Slack App

1. Go to https://api.slack.com/apps
2. Click "Create New App" → "From scratch"
3. Give your app a name and select your workspace
4. Navigate to "OAuth & Permissions"
5. Add the following Bot Token Scopes:
   - `channels:read` - View basic information about public channels
   - `channels:write` - Manage public channels
   - `channels:history` - View messages in public channels
   - `chat:write` - Send messages
   - `files:read` - View files
   - `files:write` - Upload, edit, and delete files
   - `groups:read` - View basic information about private channels
   - `groups:write` - Manage private channels
   - `groups:history` - View messages in private channels
   - `reactions:read` - View emoji reactions
   - `reactions:write` - Add and edit emoji reactions
   - `users:read` - View people in the workspace
   - `users:read.email` - View email addresses of people
   - `pins:read` - View pinned content
   - `pins:write` - Add and remove pinned messages
   - `search:read` - Search workspace content
6. Install the app to your workspace
7. Copy the "Bot User OAuth Token" (starts with `xoxb-`)

## Environment Variables

```bash
export SLACK_BOT_TOKEN="xoxb-your-bot-token-here"
export OLLAMA_API_KEY="your-ollama-api-key"
```

## Running the Example

```bash
cd cookbook/tools/slack_example
go run main.go
```

## Example Usage

### With Agent

```go
// Create Slack tool
slackTool := tools.NewSlackTool(slackToken)

// Create agent with Slack tool
agent, err := agent.NewAgent(agent.AgentConfig{
    Context: ctx,
    Model:   ollamaModel,
    Tools:   []toolkit.Tool{slackTool},
    Instructions: "You are a helpful assistant that can interact with Slack.",
})

// Use natural language
response, err := agent.Run(ctx, "Send a message 'Hello team!' to #general")
```

### Direct Tool Usage

```go
// Create Slack tool
slackTool := tools.NewSlackTool(slackToken)

// Execute takes the method name, prefixed with "slack_", and JSON arguments
call := func(method string, args map[string]interface{}) (string, error) {
    input, err := json.Marshal(args)
    if err != nil {
        return "", err
    }
    result, err := slackTool.Execute(method, input)
    if err != nil {
        return "", err
    }
    return result.(string), nil
}

// Send a message directly
result, err := call("slack_sendMessage", map[string]interface{}{
    "channel": "C1234567890", // Channel ID
    "text":    "Hello from Agno!",
})

// List channels
result, err := call("slack_listChannels", map[string]interface{}{
    "limit":  10,
})

// Get channel history
result, err := call("slack_getChannelHistory", map[string]interface{}{
    "channel": "C1234567890",
    "limit":   20,
})

// Add reaction to message
result, err := call("slack_addReaction", map[string]interface{}{
    "channel":   "C1234567890",
    "timestamp": "1234567890.123456",
    "emoji":     "thumbsup",
})

// Upload file
result, err := call("slack_uploadFile", map[string]interface{}{
    "channels": "C1234567890",
    "content":  "File content here",
    "filename": "report.txt",
    "title":    "Monthly Report",
})
```

## Advanced Features

### Thread Management

```go
// Send a message and get timestamp
result, _ := call("slack_sendMessage", map[string]interface{}{
    "channel": "C1234567890",
    "text":    "Starting a discussion",
})

// Parse result to get timestamp
var response map[string]interface{}
json.Unmarshal([]byte(result), &response)
timestamp := response["timestamp"].(string)

// Reply in thread
call("slack_sendThreadReply", map[string]interface{}{
    "channel":   "C1234567890",
    "thread_ts": timestamp,
    "text":      "This is a reply in the thread",
})

// Get all thread replies
call("slack_getThreadReplies", map[string]interface{}{
    "channel":   "C1234567890",
    "thread_ts": timestamp,
})
```

### Channel Management

```go
// Create a new channel
result, _ := call("slack_createChannel", map[string]interface{}{
    "name":       "project-alpha",
    "is_private": false,
})

// Set channel topic
call("slack_setChannelTopic", map[string]interface{}{
    "channel": "C1234567890",
    "topic":   "Discussion about Project Alpha",
})

// Set channel purpose
call("slack_setChannelPurpose", map[string]interface{}{
    "channel": "C1234567890",
    "purpose": "Coordinate Project Alpha development",
})

// Invite users to channel
call("slack_inviteToChannel", map[string]interface{}{
    "channel": "C1234567890",
    "users":   []string{"U1234567890", "U0987654321"},
})
```

### Search and Discovery

```go
// Search messages
result, _ := call("slack_searchMessages", map[string]interface{}{
    "query":  "project deadline",
    "count":  20,
})

// Search files
result, _ := call("slack_searchFiles", map[string]interface{}{
    "query":  "report.pdf",
    "count":  10,
})

// List files by user
result, _ := call("slack_listFiles", map[string]interface{}{
    "user":   "U1234567890",
    "count":  20,
})
```

## Error Handling

On success, every method returns a JSON string with `"success": true` and its data:

```json
{
  "success": true,
  "message": "Message sent successfully",
  "channel": "C1234567890",
  "timestamp": "1234567890.123456"
}
```

On failure, `Execute` returns a Go error, such as `failed to send message: channel_not_found`.
An agent receives that error as the tool's answer.

## Best Practices

1. **Rate Limiting**: Slack has rate limits. Implement exponential backoff for retries
2. **Token Security**: Never commit tokens to version control
3. **Scopes**: Request only the OAuth scopes you need
4. **Channel IDs**: Use channel IDs (not names) for reliability
5. **Error Handling**: Always check the returned `error`
6. **Timestamps**: Store message timestamps for thread replies and reactions

## Common Use Cases

### 1. Automated Notifications

```go
agent.Run(ctx, "Send a notification to #alerts that the deployment is complete")
```

### 2. Team Coordination

```go
agent.Run(ctx, "Create a channel called 'sprint-planning' and invite @john and @jane")
```

### 3. Information Retrieval

```go
agent.Run(ctx, "Search for messages about 'budget' in the last week")
```

### 4. File Management

```go
agent.Run(ctx, "Upload the quarterly report to #management channel")
```

### 5. User Management

```go
agent.Run(ctx, "Get information about user @john and check if they're online")
```

## Troubleshooting

### "missing_scope" Error
- Check that your bot has the required OAuth scopes
- Reinstall the app to your workspace after adding scopes

### "channel_not_found" Error
- Verify the channel ID is correct
- Ensure the bot is a member of the channel (for private channels)

### "not_authed" or "invalid_auth" Error
- Check that your SLACK_BOT_TOKEN is correct
- Verify the token hasn't been revoked

### "message_not_found" Error
- Verify the message timestamp is correct
- Check that the message hasn't been deleted

## References

- [Slack API Documentation](https://api.slack.com/docs)
- [Slack Bot Token Scopes](https://api.slack.com/scopes)
- [Slack API Methods](https://api.slack.com/methods)
- [Agno Documentation](https://github.com/devalexandre/agno-golang)

## License

This example is part of the Agno project and follows the same license.
