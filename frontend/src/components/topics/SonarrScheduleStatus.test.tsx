import { describe, expect, it } from "vitest";
import { render, screen } from "@testing-library/react";

import { SonarrScheduleStatus } from "./TopicRow";
import type { SonarrSchedule } from "@/lib/api";

const base: SonarrSchedule = {
  topic_id: "t1", instance_id: "i1", series_id: 7, season_number: 2,
  first_episode_number: 3, state: "checking", topic_status: "active",
  next_episode_at: "2026-12-04T00:00:00Z", next_check_at: "2026-12-04T12:30:00Z",
  last_synced_at: "2026-12-04T12:00:00Z",
};

describe("SonarrScheduleStatus", () => {
  it("shows import-wait status and both schedule dates", () => {
    render(<SonarrScheduleStatus schedule={base} />);
    expect(screen.getByText(/Checking until Sonarr imports/)).toBeInTheDocument();
    expect(screen.getByText(/Next episode/)).toBeInTheDocument();
    expect(screen.getByText(/Next check/)).toBeInTheDocument();
  });

  it("shows manual pause without claiming another check", () => {
    render(<SonarrScheduleStatus schedule={{ ...base, topic_status: "paused" }} />);
    expect(screen.getByText(/Monitoring paused/)).toBeInTheDocument();
    expect(screen.queryByText(/12:30/)).not.toBeInTheDocument();
  });

  it("shows completed season", () => {
    render(<SonarrScheduleStatus schedule={{ ...base, state: "season_complete", next_episode_at: null }} />);
    expect(screen.getByText(/Season complete/)).toBeInTheDocument();
  });

  it("shows a paused import warning", () => {
    render(<SonarrScheduleStatus schedule={{ ...base, last_warning: "Could not match files" }} />);
    expect(screen.getByRole("alert")).toHaveTextContent("Could not match files");
  });
});
