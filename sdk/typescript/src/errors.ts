export class BrowserGridError extends Error {
  readonly statusCode?: number;
  readonly response?: unknown;

  constructor(message: string, statusCode?: number, response?: unknown) {
    super(message);
    this.name = "BrowserGridError";
    this.statusCode = statusCode;
    this.response = response;
  }
}

export class CapacityError extends BrowserGridError {
  constructor(message = "No available slot in the browser pool") {
    super(message, 503);
    this.name = "CapacityError";
  }
}

export class WaitTimeoutError extends BrowserGridError {
  constructor(timeoutSeconds: number) {
    super(`No available slot after waiting ${timeoutSeconds}s`);
    this.name = "WaitTimeoutError";
  }
}
