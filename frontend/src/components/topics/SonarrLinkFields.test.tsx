import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { useState } from "react";

vi.mock("@/lib/api", () => ({ api: { get: vi.fn(async (path: string) => {
  if (path === "/topics/sonarr-instances") return [{ id: "inst-1", name: "Home Sonarr" }];
  return [{ id: 7, title: "Actual Show", seasons: [{ seasonNumber: 1 }, { seasonNumber: 2 }] }];
}) } }));

import { SonarrLinkFields, type SonarrLinkValue } from "./SonarrLinkFields";

function Form() {
  const [value, setValue] = useState<SonarrLinkValue>({ instanceId: "", seriesId: "", seasonNumber: "" });
  return <><SonarrLinkFields value={value} onChange={setValue} /><output data-testid="selected">{JSON.stringify(value)}</output></>;
}

describe("SonarrLinkFields", () => {
  it("selects a connected instance, a library series ID and a season", async () => {
    const user = userEvent.setup();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(<QueryClientProvider client={client}><Form /></QueryClientProvider>);
    await user.selectOptions(await screen.findByLabelText("Instance"), "inst-1");
    await user.type(await screen.findByLabelText("Find series"), "Actual");
    await user.selectOptions(await screen.findByLabelText("Sonarr series"), "7");
    await user.selectOptions(screen.getByLabelText("Season"), "2");
    expect(screen.getByTestId("selected")).toHaveTextContent('"instanceId":"inst-1","seriesId":"7","seasonNumber":"2"');
  });
});
