import type { RuleState } from "./types";

export interface ToolboxLimitation {
  id: string;
  name: string;
  state: RuleState | "enforced" | "not_applicable";
  scope: string;
  owner_only: boolean;
  switch?: { id: string; state: RuleState; expires_at?: number };
}

export interface ToolboxLimitations {
  owner_can_change: boolean;
  limitations: ToolboxLimitation[];
}

export const LIMITATION_STATE_LABEL: Record<ToolboxLimitation["state"], string> = {
  block: "Blocked",
  hold: "Held for owner",
  allow: "Allowed",
  enforced: "Enforced · switch not yet available",
  not_applicable: "Not applicable on this machine",
};
