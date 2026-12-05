import { useCallback, useEffect, useState, type FormEvent } from "react";
import { RefreshCw } from "lucide-react";
import { Section } from "@/components/page";
import { Button } from "@/components/ui/button";
import { api } from "@/lib/api";
import { toolboxApi } from "@/lib/toolbox";
import { LIMITATION_STATE_LABEL, type ToolboxLimitation, type ToolboxLimitations } from "@/lib/toolbox-limitations";
import type { RuleState } from "@/lib/types";

export function ResourceLimitations() {
  const [view, setView] = useState<ToolboxLimitations>();
  const [error, setError] = useState("");
  const load = useCallback(async () => {
    try {
      setView(await toolboxApi.limitations());
      setError("");
    } catch (err) {
      setError((err as Error).message || "Could not read the limitations.");
    }
  }, []);
  useEffect(() => void load(), [load]);
  useEffect(() => {
    const now = Date.now();
    const expiries = (view?.limitations ?? []).flatMap((row) => row.switch?.expires_at ? [row.switch.expires_at] : []);
    if (expiries.length === 0) return;
    // A timer only refreshes the readback. The server applies expiry.
    const delay = Math.min(2_147_483_647, Math.max(1_000, Math.min(...expiries) - now + 250));
    const timer = setTimeout(() => void load(), delay);
    return () => clearTimeout(timer);
  }, [view, load]);

  return (
    <Section
      className="mt-8"
      title="Limitations"
      right={<Button variant="ghost" size="sm" onClick={() => void load()} aria-label="Refresh limitations"><RefreshCw />Refresh</Button>}
    >
      {error && <p className="mb-2 text-sm text-state-error" role="alert">{error}</p>}
      {!view && !error && <p className="text-sm text-muted-foreground" aria-busy="true">Loading limitations…</p>}
      {view && (
        <ul className="divide-y rounded-xl border bg-card">
          {view.limitations.map((row) => (
            <li key={row.id} data-limitation={row.id} className="grid min-w-0 gap-3 px-4 py-3 md:grid-cols-[minmax(0,1fr)_auto]">
              <div className="min-w-0 space-y-1">
                <div className="flex flex-wrap items-baseline gap-x-2">
                  <h3 className="text-sm font-medium">{row.name}</h3>
                  {row.owner_only && <span className="text-2xs font-medium text-muted-foreground">Owner only</span>}
                </div>
                <p className="text-xs break-words text-muted-foreground">{row.scope}</p>
                <p className="text-xs">
                  {LIMITATION_STATE_LABEL[row.state]}
                  {row.switch?.expires_at && (
                    <span className="text-muted-foreground">
                      {" · Expires "}
                      <time dateTime={new Date(row.switch.expires_at).toISOString()}>{new Date(row.switch.expires_at).toLocaleString()}</time>
                    </span>
                  )}
                </p>
              </div>
              {view.owner_can_change && row.switch && (
                <LimitationControl key={`${row.switch.state}-${row.switch.expires_at ?? 0}`} row={row} control={row.switch} onSaved={load} />
              )}
            </li>
          ))}
        </ul>
      )}
    </Section>
  );
}

const SELECT = "h-8 min-w-0 rounded-md border bg-background px-2 text-xs text-foreground";
const STATES: RuleState[] = ["block", "hold", "allow"];

function LimitationControl({
  row, control, onSaved,
}: {
  row: ToolboxLimitation;
  control: NonNullable<ToolboxLimitation["switch"]>;
  onSaved: () => Promise<void>;
}) {
  const [state, setState] = useState(control.state);
  const [duration, setDuration] = useState("0");
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const changed = state !== control.state || duration !== "0" || !!control.expires_at;

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setSaving(true);
    setError("");
    try {
      await api.putRuleState(control.id, state, Number(duration));
      await onSaved();
    } catch (err) {
      setError((err as Error).message || "Could not save this limitation.");
    } finally {
      setSaving(false);
    }
  }

  return (
    <form onSubmit={(event) => void save(event)} className="space-y-1 md:self-start">
      <div className="flex flex-wrap items-center gap-2">
        <select aria-label={`${row.name} state`} className={SELECT} disabled={saving} value={state} onChange={(event) => setState(event.target.value as RuleState)}>
          {STATES.map((value) => <option key={value} value={value}>{LIMITATION_STATE_LABEL[value]}</option>)}
        </select>
        <select aria-label={`${row.name} duration`} className={SELECT} disabled={saving} value={duration} onChange={(event) => setDuration(event.target.value)}>
          <option value="0">Until changed</option>
          <option value="900">15 minutes</option>
          <option value="3600">1 hour</option>
          <option value="14400">4 hours</option>
        </select>
        <Button type="submit" variant="outline" size="sm" disabled={saving || !changed}>Apply</Button>
      </div>
      {error && <p className="text-xs text-state-error" role="alert">{error}</p>}
    </form>
  );
}
