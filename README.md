## Workflow Templates
### Router
```json
{
  "name": "Router",
  "description": "Route incoming requests to the appropriate handler",
  "inputs": {
    "request": {
      "type": "object",
      "properties": {
        "method": {
          "type": "string"
        },
        "path": {
          "type": "string"
        },
        "body": {
          "type": "object"
        }
      }
    }
  },
  "outputs": {
    "response": {
      "type": "object"
    }
  },
  "handlers": [
    {
      "method": "GET",
      "path": "/users",
      "handler": "get_users"
    },
    {
      "method": "POST",
      "path": "/users",
      "handler": "create_user"
    }
  ]
}
```

### RAG
```json
{
  "name": "RAG",
  "description": "Run a Ragged Agent",
  "inputs": {
    "agent": {
      "type": "object",
      "properties": {
        "name": {
          "type": "string"
        },
        "type": {
          "type": "string"
        }
      }
    }
  },
  "outputs": {
    "result": {
      "type": "object"
    }
  },
  "handlers": [
    {
      "name": "run_ragged_agent",
      "handler": "run_ragged_agent"
    }
  ]
}
```

### Tool Agent
```json
{
  "name": "Tool Agent",
  "description": "Run a Tool Agent",
  "inputs": {
    "tool": {
      "type": "object",
      "properties": {
        "name": {
          "type": "string"
        },
        "type": {
          "type": "string"
        }
      }
    }
  },
  "outputs": {
    "result": {
      "type": "object"
    }
  },
  "handlers": [
    {
      "name": "run_tool_agent",
      "handler": "run_tool_agent"
    }
  ]
}
```