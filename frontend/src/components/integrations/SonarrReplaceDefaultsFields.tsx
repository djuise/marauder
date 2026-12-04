import { Field } from "@/components/integrations/SonarrFields";
import { SELECT_CLASS } from "@/components/topics/SeasonEpisodePicker";
import { useT } from "@/i18n";

interface Props {
  replace: boolean | null;
  onReplaceChange: (value: boolean | null) => void;
}

export function SonarrReplaceDefaultsFields({ replace, onReplaceChange }: Props) {
  const t = useT();
  return (
    <>
      <Field label={t("settings.sonarr.defaultReplaceOnUpdate")}>
        <select
          aria-label={t("settings.sonarr.defaultReplaceOnUpdate")}
          value={replace === null ? "inherit" : String(replace)}
          onChange={(e) => onReplaceChange(e.target.value === "inherit" ? null : e.target.value === "true")}
          className={SELECT_CLASS}
        >
          <option value="inherit">{t("settings.sonarr.automaticReplace")}</option>
          <option value="true">{t("common.on")}</option>
          <option value="false">{t("common.off")}</option>
        </select>
      </Field>
      <p className="text-xs text-muted-foreground">{t("settings.sonarr.keepOldFiles")}</p>
    </>
  );
}
