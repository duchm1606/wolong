/* Types for the vendored agent-tree (index.js): upstream ships it as a plain-JavaScript bundle, so the surface
 * Wolong uses is declared here. `statusWord`, `meter` and `bar` are the Wolong patch; see the header of index.js. */
import type { ReactElement, ReactNode } from "react";

export type AgentTreeStatus = "queued" | "running" | "waiting" | "done" | "failed" | "stopped";

export interface AgentTreeNode {
  id: string;
  name: string;
  status: AgentTreeStatus;
  /** Wolong: the status in the product's own words. */
  statusWord?: string;
  /** What the tile beside the name shows; without it, the name's initials. */
  avatar?: ReactNode;
  model?: string;
  /** A line or two under the name. */
  task?: string;
  /** Wolong: usage text in place of a summed dollar cost. */
  meter?: string;
  /** Unix ms. With no `ended`, a running node's clock ticks. */
  started?: number;
  ended?: number;
  extra?: ReactNode;
  children?: AgentTreeNode[];
}

export interface AgentTreeProps<N extends AgentTreeNode = AgentTreeNode> {
  root: N;
  /** Names the tree for assistive tech (and heads the bar, when the bar is shown). */
  title?: string;
  defaultCollapsed?: string[];
  onSelect?: (node: N) => void;
  /** A node id: the rest of the tree steps back so that branch stands out. */
  selected?: string;
  top?: ReactNode;
  className?: string;
  /** Wolong: false leaves out the header bar (agent count, dollar total, approve / reject popups). */
  bar?: boolean;
}

export declare function AgentTree<N extends AgentTreeNode = AgentTreeNode>(props: AgentTreeProps<N>): ReactElement;
export default AgentTree;
