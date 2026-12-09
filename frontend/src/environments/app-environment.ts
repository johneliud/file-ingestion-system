/** Shape of the public build configuration shared by every environment file. */
export interface AppEnvironment {
  readonly production: boolean;
  /** Origin of the API. An empty value keeps requests same-origin, which is how this application runs. */
  readonly apiBaseUrl: string;
}
