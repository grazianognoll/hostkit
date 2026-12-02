export class ApiError extends Error {
  constructor(status, payload) {
    const message = typeof payload?.error === "string" ? payload.error
      : typeof payload?.message === "string" ? payload.message
      : status ? `Request failed (HTTP ${status}).` : "Could not reach HostKit. Try again.";
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = typeof payload?.code === "string" ? payload.code : undefined;
    this.payload = payload;
  }
}
