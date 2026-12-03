import { describe, it, expect, vi, beforeEach } from "vitest";
import { screen, waitFor } from "@testing-library/svelte";
import Page from "./+page.svelte";
import { getOrgPersonalMcp } from "$lib/api/personalMcpSwitch";
import {
  acme,
  acmeAdmin,
  contributor,
  renderTab,
} from "$lib/testing/orgFixtures";

const route = vi.hoisted(() => ({ page: { url: new URL("http://huddle.test/orgs/acme") } }));
vi.mock("$app/state", () => route);
const gotoMock = vi.hoisted(() => vi.fn());
vi.mock("$app/navigation", () => ({ goto: gotoMock }));

vi.mock("$lib/api/personalMcpSwitch", () => ({
  getOrgPersonalMcp: vi.fn(),
  setOrgPersonalMcp: vi.fn(),
  getProjectPersonalMcp: vi.fn(),
  setProjectPersonalMcp: vi.fn(),
}));

const getMock = vi.mocked(getOrgPersonalMcp);

beforeEach(() => {
  vi.clearAllMocks();
  route.page.url = new URL("http://huddle.test/orgs/acme");
  getMock.mockResolvedValue({
    allow_personal_mcp: false,
    default_allow_personal_mcp: false,
    explicit: false,
  });
});

describe("details tab (IMM-2365)", () => {
  it("shows the name, the slug and when the organization was created", () => {
    renderTab(Page);
    expect(screen.getByRole("heading", { name: "Details" })).toBeTruthy();
    const terms = screen.getAllByRole("term").map((t) => t.textContent);
    expect(terms).toEqual(["Name", "Slug", "Created"]);
    const defs = screen.getAllByRole("definition").map((d) => d.textContent);
    expect(defs[0]).toBe("Acme");
    expect(defs[1]).toBe("acme");
    expect(defs[2]).toMatch(/Dec 31, 2025|Jan 1, 2026/);
    expect(gotoMock).not.toHaveBeenCalled();
  });

  it("shows the same to a lesser role", () => {
    renderTab(Page, { me: contributor });
    expect(screen.getAllByRole("definition")[0].textContent).toBe("Acme");
  });
});

describe("personal MCP switch on the details tab (IMM-2749)", () => {
  it("offers it to someone who may patch the organization, reading it by id", async () => {
    renderTab(Page, { me: acmeAdmin });
    expect(await screen.findByRole("checkbox")).toBeTruthy();
    expect(getMock).toHaveBeenCalledWith(undefined, acme.id);
  });

  it("does not offer it, nor ask for it, to a lesser role", () => {
    renderTab(Page, { me: contributor });
    expect(screen.queryByRole("checkbox")).toBeNull();
    expect(getMock).not.toHaveBeenCalled();
  });
});

describe('the MCP sign-in return (IMM-2745)', () => {
	it('forwards the callback of an organization server to the MCP servers tab, keeping only its own parameters', async () => {
		route.page.url = new URL('http://huddle.test/orgs/00000000?tab=mcp&mcp_server=wiki&mcp_result=connected&other=x');
		renderTab(Page);
		await waitFor(() => expect(gotoMock).toHaveBeenCalledTimes(1));
		expect(gotoMock).toHaveBeenCalledWith('/orgs/acme/mcp-servers?mcp_server=wiki&mcp_result=connected', { replaceState: true });
	});

	it('forwards with no query when the callback carried nothing', async () => {
		route.page.url = new URL('http://huddle.test/orgs/acme?tab=mcp');
		renderTab(Page);
		await waitFor(() => expect(gotoMock).toHaveBeenCalledWith('/orgs/acme/mcp-servers', { replaceState: true }));
	});

	it('does not forward any other tab value', () => {
		route.page.url = new URL('http://huddle.test/orgs/acme?tab=email&mcp_result=connected');
		renderTab(Page);
		expect(gotoMock).not.toHaveBeenCalled();
	});
});
