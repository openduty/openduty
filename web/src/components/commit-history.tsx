const statuses: Record<string, [string, string]> = {
  S: ["Signed", "bg-emerald-600 dark:bg-emerald-400"],
  M: ["Missed", "bg-red-600 dark:bg-red-400"],
  N: ["Nil vote", "bg-amber-500"],
  I: ["Inactive", "bg-slate-400"],
};

export function CommitHistory({ votes, height }: { votes: string; height?: number }) {
  return (
    <>
      <div role="group" aria-label="Block signatures, oldest first" className="grid grid-cols-20 gap-0.5">
        {Array.from(votes, (vote, i) => {
          const [status, color] = statuses[vote] ?? ["Unknown", "bg-slate-300"];
          const block = height === undefined ? `Observation ${i + 1}` : `Block ${height - votes.length + i + 1}`;
          const label = `${block} · ${status}`;
          return <span key={block} role="img" aria-label={label} title={label} className={`aspect-square rounded-[2px] ${color}`} />;
        })}
      </div>
      <div className="flex flex-wrap gap-x-3 gap-y-1 text-xs text-slate-600 dark:text-slate-400">
        {Object.entries(statuses).map(([code, [label, color]]) => (
          (code === "S" || code === "M" || votes.includes(code)) &&
          <span key={code} className="inline-flex items-center gap-1"><span className={`size-2 rounded-[2px] ${color}`} />{label}</span>
        ))}
        <span className="ml-auto">Oldest first</span>
      </div>
    </>
  );
}
