/**
 * What the hub calls a machine.
 *
 * A node reports its own hostname, which is what identifies it on the network;
 * an operator may give it a name of their own, which is what every screen that
 * names a machine draws. One fallback, in one place, so the screens agree.
 */
export function machineName(node: { name: string; displayName: string }): string {
  return node.displayName === '' ? node.name : node.displayName
}
