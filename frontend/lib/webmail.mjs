export function submitWebmailLaunch(launch, targetWindow) {
  if (!launch?.action) throw new Error("Webmail is not available for this mailbox.");
  if (launch.sso && launch.method === "POST") {
    if (!launch.token) throw new Error("Webmail sign-in did not return a launch token.");
    const doc = targetWindow.document;
    const form = doc.createElement("form");
    form.method = "POST";
    form.action = launch.action;
    form.acceptCharset = "UTF-8";
    const input = doc.createElement("input");
    input.type = "hidden";
    input.name = "token";
    input.value = launch.token;
    form.appendChild(input);
    doc.body.appendChild(form);
    form.submit();
    return;
  }
  targetWindow.location = launch.action;
}

export async function openMailboxWebmail(mailboxId, { api, openWindow = defaultOpenWindow } = {}) {
  const tab = openWindow();
  if (!tab) throw new Error("Allow pop-ups for HostKit to open webmail.");
  try {
    const launch = await api("/api/me/mailcow/webmail", { method: "POST", body: { mailbox_id: mailboxId } });
    submitWebmailLaunch(launch, tab);
    return launch;
  } catch (error) {
    tab.close?.();
    throw error;
  }
}

function defaultOpenWindow() {
  return window.open("about:blank", "_blank");
}
