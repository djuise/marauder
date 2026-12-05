import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { api } from "@/lib/api";
import { Label } from "@/components/ui/label";
import { Input } from "@/components/ui/input";
import { useT } from "@/i18n";

export type SonarrLinkValue = { instanceId: string; seriesId: string; seasonNumber: string };
type Instance = { id: string; name: string };
type Series = { id: number; title: string; seasons: { seasonNumber: number }[] };

export function SonarrLinkFields({ value, onChange }: { value: SonarrLinkValue; onChange: (v: SonarrLinkValue) => void }) {
  const t = useT();
  const [search, setSearch] = useState("");
  const instances = useQuery({ queryKey: ["sonarr-link-instances"], queryFn: () => api.get<Instance[]>("/topics/sonarr-instances") });
  const series = useQuery({
    queryKey: ["sonarr-link-series", value.instanceId],
    queryFn: () => api.get<Series[]>(`/topics/sonarr-instances/${value.instanceId}/series`),
    enabled: !!value.instanceId,
  });
  const selected = series.data?.find((s) => String(s.id) === value.seriesId);
  const matches = series.data?.filter((s) => String(s.id) === value.seriesId || s.title.toLowerCase().includes(search.toLowerCase())) ?? [];
  if (instances.isError) return <p role="alert" className="text-sm text-destructive">{t("topics.sonarrLink.instancesError")}</p>;
  if (!instances.data?.length && !value.instanceId) return null;
  return (
    <div className="space-y-3 rounded-md border border-border/60 p-3">
      <p className="text-sm font-medium">{t("topics.sonarrLink.title")}</p>
      <div className="space-y-1"><Label htmlFor="sonarr-instance">{t("topics.sonarrLink.instance")}</Label>
        <select id="sonarr-instance" className="w-full rounded-md border bg-background px-3 py-2 text-sm" value={value.instanceId}
          onChange={(e) => onChange({ instanceId: e.target.value, seriesId: "", seasonNumber: "" })}>
          <option value="">{t("topics.sonarrLink.none")}</option>
          {instances.data?.map((i) => <option value={i.id} key={i.id}>{i.name}</option>)}
        </select>
      </div>
      {value.instanceId && <>
        {series.isError && <p role="alert" className="text-sm text-destructive">{t("topics.sonarrLink.seriesError")}</p>}
        <div className="space-y-1"><Label htmlFor="sonarr-search">{t("topics.sonarrLink.search")}</Label>
          <Input id="sonarr-search" value={search} onChange={(e) => setSearch(e.target.value)} placeholder={t("topics.sonarrLink.searchHint")} />
          <select aria-label={t("topics.sonarrLink.series")} className="w-full rounded-md border bg-background px-3 py-2 text-sm" value={value.seriesId} required
            onChange={(e) => onChange({ ...value, seriesId: e.target.value, seasonNumber: "" })}>
            <option value="">{t("topics.sonarrLink.chooseSeries")}</option>
            {matches.map((s) => <option key={s.id} value={s.id}>{s.title} (ID {s.id})</option>)}
          </select>
        </div>
        {selected && <div className="space-y-1"><Label htmlFor="sonarr-season">{t("topics.sonarrLink.season")}</Label>
          <select id="sonarr-season" required className="w-full rounded-md border bg-background px-3 py-2 text-sm" value={value.seasonNumber}
            onChange={(e) => onChange({ ...value, seasonNumber: e.target.value })}>
            <option value="">{t("topics.sonarrLink.chooseSeason")}</option>
            {selected.seasons.map((s) => <option key={s.seasonNumber} value={s.seasonNumber}>{s.seasonNumber}</option>)}
          </select>
        </div>}
        <p className="text-xs text-muted-foreground">{t("topics.sonarrLink.help")}</p>
      </>}
    </div>
  );
}
