/** One of a topic's terminals: the topic it belongs to and its own id. */
export type TopicTerminal = { topic: string; id: string }

/**
 * What a terminal's pane is keyed by: its topic and its id. The pair names one
 * shell for as long as it exists.
 */
export function terminalKey(terminal: TopicTerminal): string {
  return `${terminal.topic}:${terminal.id}`
}

/**
 * Builds what the pane calls to open its socket — and, as much as the function
 * itself, its identity. The pane closes its socket and disposes its screen when
 * this changes, so it is built from the machine and the terminal and nothing
 * else.
 */
export function opener(
  api: { terminalAttachUrl(nodeId: string, terminalId: string): Promise<string> },
  node: string,
  terminal: string,
): () => Promise<string> {
  return () => api.terminalAttachUrl(node, terminal)
}
