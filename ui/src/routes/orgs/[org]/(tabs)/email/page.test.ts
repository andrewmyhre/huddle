import { describe, it, expect, vi, beforeEach } from "vitest";
import { screen, fireEvent, waitFor } from "@testing-library/svelte";
import Page from "./+page.svelte";
import { ApiError } from "$lib/api";
import {
  getOrgEmail,
  setOrgEmail,
  sendOrgEmailTest,
  type OrgEmail,
} from "$lib/api/orgEmail";
import {
  acme,
  acmeAdmin,
  acmeOwner,
  contributor,
  providerManager,
  renderTab,
} from "$lib/testing/orgFixtures";

vi.mock("$lib/api/orgEmail", () => ({
  getOrgEmail: vi.fn(),
  setOrgEmail: vi.fn(),
  sendOrgEmailTest: vi.fn(),
}));

const getMock = vi.mocked(getOrgEmail);
const setMock = vi.mocked(setOrgEmail);
const testMock = vi.mocked(sendOrgEmailTest);

const sesConfigured: OrgEmail = {
  configured: true,
  enabled: true,
  kind: "ses",
  sender_address: "agents@acme.example",
  ses: {
    region: "us-east-1",
    access_key_id: "AKIAFAKEKEY0000001",
    has_secret: true,
  },
};

beforeEach(() => {
  vi.clearAllMocks();
  getMock.mockResolvedValue({ configured: false, enabled: false });
  setMock.mockImplementation(async (_c, _id, b) => ({
    ...sesConfigured,
    sender_address: b.sender_address,
  }));
  testMock.mockResolvedValue({ sent_to: "me@acme.example" });
});

const field = (label: string) =>
  screen.getByLabelText(label) as HTMLInputElement;

describe("organization email tab (IMM-2753)", () => {
  it.each([
    ["an Organization Admin", acmeAdmin],
    ["an Organization Owner", acmeOwner],
  ])("lets %s set up SES, sending the secret once", async (_n, me) => {
    renderTab(Page, { me });
    await screen.findByText("No email backend is set up yet.");
    expect(getMock).toHaveBeenCalledWith(undefined, acme.id);
    await fireEvent.input(field("Sender address"), {
      target: { value: "agents@acme.example" },
    });
    await fireEvent.input(field("AWS region"), {
      target: { value: "us-east-1" },
    });
    await fireEvent.input(field("Access key id"), {
      target: { value: "AKIAFAKEKEY0000001" },
    });
    await fireEvent.input(field("Secret access key"), {
      target: { value: "the-secret" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(setMock).toHaveBeenCalledTimes(1));
    expect(setMock.mock.calls[0][1]).toBe(acme.id);
    expect(setMock.mock.calls[0][2]).toMatchObject({
      kind: "ses",
      enabled: true,
      sender_address: "agents@acme.example",
      ses: {
        region: "us-east-1",
        access_key_id: "AKIAFAKEKEY0000001",
        secret_access_key: "the-secret",
      },
    });
    expect(setMock.mock.calls[0][2].smtp).toBeUndefined();
    expect((await screen.findByText("Saved.")).textContent).toBe("Saved.");
    // The secret is cleared once saved, never filled back in.
    expect(field("Secret access key").value).toBe("");
  });

  it("leaves a stored secret out of the request unless one is typed", async () => {
    getMock.mockResolvedValue(sesConfigured);
    renderTab(Page, { me: acmeAdmin });
    await screen.findByDisplayValue("agents@acme.example");
    expect(field("Secret access key").placeholder).toContain("Stored");
    expect(field("Secret access key").required).toBe(false);
    expect(document.body.textContent).not.toContain("the-secret");
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(setMock).toHaveBeenCalled());
    expect(setMock.mock.calls[0][2].ses?.secret_access_key).toBeUndefined();
  });

  it("requires the secret while none is stored", async () => {
    renderTab(Page, { me: acmeAdmin });
    await screen.findByText("No email backend is set up yet.");
    expect(field("Secret access key").required).toBe(true);
  });

  it("configures SMTP: the password field appears with a username", async () => {
    renderTab(Page, { me: acmeAdmin });
    await screen.findByText("No email backend is set up yet.");
    await fireEvent.change(screen.getByLabelText("Backend"), {
      target: { value: "smtp" },
    });
    await screen.findByLabelText("SMTP host");
    expect(screen.queryByLabelText("Password")).toBeNull();
    await fireEvent.input(field("Sender address"), {
      target: { value: "a@acme.example" },
    });
    await fireEvent.input(field("SMTP host"), {
      target: { value: "smtp.acme.example" },
    });
    await fireEvent.input(field("Username (optional)"), {
      target: { value: "mailer" },
    });
    await fireEvent.input(await screen.findByLabelText("Password"), {
      target: { value: "pw" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(setMock).toHaveBeenCalled());
    const sent = setMock.mock.calls[0][2];
    expect(sent.kind).toBe("smtp");
    expect(sent.smtp).toEqual({
      host: "smtp.acme.example",
      port: 587,
      tls: "starttls",
      username: "mailer",
      password: "pw",
    });
    expect(sent.ses).toBeUndefined();
  });

  it("sends the address template only with a domain", async () => {
    getMock.mockResolvedValue(sesConfigured);
    renderTab(Page, { me: acmeAdmin });
    await screen.findByDisplayValue("agents@acme.example");
    expect(screen.queryByLabelText("Address template")).toBeNull();
    await fireEvent.input(field("Sender domain (optional)"), {
      target: { value: "mail.acme.example" },
    });
    await fireEvent.input(field("Address template"), {
      target: { value: "{project}-{org}" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(setMock).toHaveBeenCalled());
    expect(setMock.mock.calls[0][2]).toMatchObject({
      sender_domain: "mail.acme.example",
      address_template: "{project}-{org}",
    });
  });

  it("sends a test email to the caller and says where it went", async () => {
    getMock.mockResolvedValue(sesConfigured);
    renderTab(Page, { me: acmeAdmin });
    await screen.findByDisplayValue("agents@acme.example");
    await fireEvent.click(
      screen.getByRole("button", { name: "Send test email to me" }),
    );
    await waitFor(() =>
      expect(testMock).toHaveBeenCalledWith(undefined, acme.id),
    );
    expect(
      (await screen.findByText(/Sent to me@acme.example/)).textContent,
    ).toContain("Check your inbox");
  });

  it("offers no test before a backend is saved", async () => {
    renderTab(Page, { me: acmeAdmin });
    await screen.findByText("No email backend is set up yet.");
    expect(
      screen.queryByRole("button", { name: "Send test email to me" }),
    ).toBeNull();
  });

  it("shows the backend refusal of a test", async () => {
    getMock.mockResolvedValue(sesConfigured);
    testMock.mockRejectedValue(
      new ApiError(502, "POST", {
        status: 502,
        title: "Bad Gateway",
        type: "about:blank",
        detail: "SMTP authentication: 535 bad credentials",
      }),
    );
    renderTab(Page, { me: acmeAdmin });
    await screen.findByDisplayValue("agents@acme.example");
    await fireEvent.click(
      screen.getByRole("button", { name: "Send test email to me" }),
    );
    expect((await screen.findByRole("alert")).textContent).toContain(
      "535 bad credentials",
    );
  });

  it("shows the server refusal of a save and keeps what was typed", async () => {
    setMock.mockRejectedValue(
      new ApiError(422, "PUT", {
        status: 422,
        title: "Unprocessable Entity",
        type: "about:blank",
        detail: "the SMTP host is not a public address",
      }),
    );
    renderTab(Page, { me: acmeAdmin });
    await screen.findByText("No email backend is set up yet.");
    await fireEvent.input(field("Sender address"), {
      target: { value: "a@acme.example" },
    });
    await fireEvent.input(field("AWS region"), {
      target: { value: "us-east-1" },
    });
    await fireEvent.input(field("Access key id"), {
      target: { value: "AKIAFAKEKEY0000001" },
    });
    await fireEvent.input(field("Secret access key"), {
      target: { value: "typed" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect((await screen.findByRole("alert")).textContent).toContain(
      "not a public address",
    );
    expect(field("Secret access key").value).toBe("typed");
  });

  it.each([
    ["a Provider Manager", providerManager],
    ["a Contributor", contributor],
    ["no one signed in", null],
  ])("offers %s no form and asks for nothing", async (_n, me) => {
    renderTab(Page, { me });
    expect((await screen.findByRole("alert")).textContent).toContain(
      "Organization Admin or Owner",
    );
    expect(screen.queryByLabelText("Sender address")).toBeNull();
    expect(getMock).not.toHaveBeenCalled();
  });

  it("drops the Stored promise and requires the secret once the destination is edited", async () => {
    getMock.mockResolvedValue({
      configured: true,
      enabled: true,
      kind: "smtp",
      sender_address: "a@acme.example",
      smtp: {
        host: "smtp.acme.example",
        port: 587,
        tls: "starttls",
        username: "mailer",
        has_password: true,
      },
    });
    renderTab(Page, { me: acmeAdmin });
    await screen.findByDisplayValue("smtp.acme.example");
    const pw = () => field("Password");
    expect(pw().placeholder).toContain("Stored");
    expect(pw().required).toBe(false);
    for (const [label, value] of [
      ["SMTP host", "other.acme.example"],
      ["Port", "2525"],
      ["Username (optional)", "someone"],
    ] as const) {
      const el = field(label);
      const before = el.value;
      await fireEvent.input(el, { target: { value } });
      await waitFor(() => expect(pw().required).toBe(true));
      expect(pw().placeholder).toBe("");
      await fireEvent.input(el, { target: { value: before } });
      await waitFor(() => expect(pw().required).toBe(false));
      expect(pw().placeholder).toContain("Stored");
    }
  });

  it("requires a password for a new username with nothing stored", async () => {
    renderTab(Page, { me: acmeAdmin });
    await screen.findByText("No email backend is set up yet.");
    await fireEvent.change(screen.getByLabelText("Backend"), {
      target: { value: "smtp" },
    });
    await screen.findByLabelText("SMTP host");
    await fireEvent.input(field("Username (optional)"), {
      target: { value: "mailer" },
    });
    expect(
      ((await screen.findByLabelText("Password")) as HTMLInputElement).required,
    ).toBe(true);
  });

  it("requires the SES secret once the access key id is edited", async () => {
    getMock.mockResolvedValue(sesConfigured);
    renderTab(Page, { me: acmeAdmin });
    await screen.findByDisplayValue("agents@acme.example");
    expect(field("Secret access key").required).toBe(false);
    await fireEvent.input(field("Access key id"), {
      target: { value: "AKIAOTHERKEY0000002" },
    });
    await waitFor(() => expect(field("Secret access key").required).toBe(true));
    expect(field("Secret access key").placeholder).toBe("");
  });
});
