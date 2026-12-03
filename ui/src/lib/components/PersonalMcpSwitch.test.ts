import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/svelte";
import PersonalMcpSwitch from "./PersonalMcpSwitch.svelte";
import { ApiError } from "$lib/api";
import {
  getOrgPersonalMcp,
  setOrgPersonalMcp,
  getProjectPersonalMcp,
  setProjectPersonalMcp,
} from "$lib/api/personalMcpSwitch";

vi.mock("$lib/api/personalMcpSwitch", () => ({
  getOrgPersonalMcp: vi.fn(),
  setOrgPersonalMcp: vi.fn(),
  getProjectPersonalMcp: vi.fn(),
  setProjectPersonalMcp: vi.fn(),
}));

const getOrg = vi.mocked(getOrgPersonalMcp);
const setOrg = vi.mocked(setOrgPersonalMcp);
const getProject = vi.mocked(getProjectPersonalMcp);
const setProject = vi.mocked(setProjectPersonalMcp);
const ID = "33333333-3333-4333-8333-333333333333";

const orgAnswer = (allow: boolean, explicit: boolean) => ({
  allow_personal_mcp: allow,
  default_allow_personal_mcp: false,
  explicit,
});
const projectAnswer = (allow: boolean, explicit: boolean, org: boolean) => ({
  allow_personal_mcp: allow,
  default_allow_personal_mcp: false,
  explicit,
  organization_allows_personal_mcp: org,
  effective: allow && org,
});

beforeEach(() => {
  vi.clearAllMocks();
});

const box = () => screen.getByRole("checkbox") as HTMLInputElement;

describe("PersonalMcpSwitch (IMM-2749)", () => {
  it("shows an organization default off, marked as the default", async () => {
    getOrg.mockResolvedValue(orgAnswer(false, false));
    render(PersonalMcpSwitch, { scope: "organization", id: ID });
    await screen.findByRole("checkbox");
    expect(getOrg).toHaveBeenCalledWith(undefined, ID);
    expect(box().checked).toBe(false);
    expect(document.body.textContent).toContain("this organization (default)");
  });

  it("turns an organization on by its id, and says when it applies", async () => {
    getOrg.mockResolvedValue(orgAnswer(false, false));
    setOrg.mockResolvedValue(orgAnswer(true, true));
    render(PersonalMcpSwitch, { scope: "organization", id: ID });
    await screen.findByRole("checkbox");
    await fireEvent.click(box());
    await waitFor(() =>
      expect(setOrg).toHaveBeenCalledWith(undefined, ID, true),
    );
    expect((await screen.findByRole("status")).textContent).toContain(
      "next start or resume",
    );
    expect(box().checked).toBe(true);
    expect(document.body.textContent).not.toContain("(default)");
  });

  it("turns a project on, and warns while the organization still has it off", async () => {
    getProject.mockResolvedValue(projectAnswer(false, false, false));
    setProject.mockResolvedValue(projectAnswer(true, true, false));
    render(PersonalMcpSwitch, { scope: "project", id: ID });
    await screen.findByRole("checkbox");
    expect(screen.queryByTestId("personal-mcp-org-off")).toBeNull();
    await fireEvent.click(box());
    await waitFor(() =>
      expect(setProject).toHaveBeenCalledWith(undefined, ID, true),
    );
    expect(
      (await screen.findByTestId("personal-mcp-org-off")).textContent,
    ).toContain("organization has this off");
  });

  it("does not warn when the organization allows it too", async () => {
    getProject.mockResolvedValue(projectAnswer(true, true, true));
    render(PersonalMcpSwitch, { scope: "project", id: ID });
    await screen.findByRole("checkbox");
    expect(box().checked).toBe(true);
    expect(screen.queryByTestId("personal-mcp-org-off")).toBeNull();
  });

  it("puts the switch back and shows the refusal when the save fails", async () => {
    getOrg.mockResolvedValue(orgAnswer(false, false));
    setOrg.mockRejectedValue(
      new ApiError(403, "PUT", {
        status: 403,
        title: "Forbidden",
        type: "about:blank",
        detail: "no way",
      }),
    );
    render(PersonalMcpSwitch, { scope: "organization", id: ID });
    await screen.findByRole("checkbox");
    await fireEvent.click(box());
    expect((await screen.findByRole("alert")).textContent).toContain("no way");
    expect(box().checked).toBe(false);
  });

  it("shows a read failure and no switch", async () => {
    getOrg.mockRejectedValue(new ApiError(500, "GET", undefined));
    render(PersonalMcpSwitch, { scope: "organization", id: ID });
    expect((await screen.findByRole("alert")).textContent).toBe(
      "The switch could not be read.",
    );
    expect(screen.queryByRole("checkbox")).toBeNull();
  });

  it("names a non-ApiError failure of read and save", async () => {
    getOrg.mockRejectedValueOnce(new Error("offline"));
    const first = render(PersonalMcpSwitch, { scope: "organization", id: ID });
    expect((await screen.findByRole("alert")).textContent).toBe(
      "The switch could not be read.",
    );
    first.unmount();
    getOrg.mockResolvedValue(orgAnswer(false, false));
    setOrg.mockRejectedValue(new Error("offline"));
    render(PersonalMcpSwitch, { scope: "organization", id: ID });
    await screen.findByRole("checkbox");
    await fireEvent.click(box());
    expect((await screen.findByRole("alert")).textContent).toBe(
      "The switch could not be saved.",
    );
  });
});
