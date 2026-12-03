## Workflow Templates
```markdown
# RAG (Router Agent Gateway) Workflow Template

```json
{
  "name": "RAG Workflow",
  "description": "A basic workflow template for RAG",
  "steps": [
    {
      "name": "Step 1",
      "action": "action1"
    },
    {
      "name": "Step 2",
      "action": "action2"
    }
  ]
}
```

# Router Workflow Template

```json
{
  "name": "Router Workflow",
  "description": "A basic workflow template for Router",
  "steps": [
    {
      "name": "Step 1",
      "action": "action1"
    },
    {
      "name": "Step 2",
      "action": "action2"
    }
  ]
}
```

# Tool Agent Workflow Template

```json
{
  "name": "Tool Agent Workflow",
  "description": "A basic workflow template for Tool Agent",
  "steps": [
    {
      "name": "Step 1",
      "action": "action1"
    },
    {
      "name": "Step 2",
      "action": "action2"
    }
  ]
}
```

## Workflow Configuration
```markdown
To configure the workflow templates, create a new file in the `config` directory with a `.json` extension, e.g. `workflow.json`. Add the following configuration:
```json
{
  "workflows": [
    {
      "name": "RAG Workflow",
      "template": "RAG Workflow Template"
    },
    {
      "name": "Router Workflow",
      "template": "Router Workflow Template"
    },
    {
      "name": "Tool Agent Workflow",
      "template": "Tool Agent Workflow Template"
    }
  ]
}
```
## Running the Workflows
```bash
uv run flow --config=workflow.json
```
```|im_endassistant
assistant