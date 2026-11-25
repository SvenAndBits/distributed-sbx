export type MCPLevel = 'allow' | 'approval' | 'blocked'
export type MCPOverrides = Record<string, MCPLevel>

export interface MCPTool {
  name: string
  group: string
  title: string
  description: string
  info?: string
  defaultLevel: MCPLevel
  inputSchema: Record<string, unknown>
  level: MCPLevel
}

export interface MCPCatalog {
  tools: MCPTool[]
  overrides: MCPOverrides
}

export interface MCPTopicSettings {
  enabled: boolean
  overrides: MCPOverrides
}

export interface MCPApproval {
  id: string
  topicId: string
  topicName?: string
  tool: string
  arguments: Record<string, unknown>
  target?: { topicId?: string; nodeId?: string }
  expiresAt: string
}

export type MCPDecision = 'once' | 'always' | 'deny'

export interface MCPClient {
  mcpCatalog(): Promise<MCPCatalog>
  setMCPTool(tool: string, level: MCPLevel | undefined): Promise<void>
  topicMCP(topicId: string): Promise<MCPTopicSettings>
  setTopicMCP(topicId: string, enabled: boolean): Promise<void>
  setTopicMCPTool(topicId: string, tool: string, level: MCPLevel | undefined): Promise<void>
  mcpApprovals(): Promise<{ approvals: MCPApproval[] }>
  decideMCPApproval(id: string, decision: MCPDecision): Promise<void>
}
