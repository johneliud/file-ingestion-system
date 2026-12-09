import { Component, ElementRef, computed, effect, inject, signal, viewChild } from '@angular/core';
import {
  FormField,
  FormRoot,
  TreeValidationResult,
  email,
  form,
  required,
} from '@angular/forms/signals';
import { ActivatedRoute, Router, RouterLink } from '@angular/router';
import { firstValueFrom } from 'rxjs';

import { AuthService } from '../auth/auth.service';
import { UNMAPPED_FAILURE, isAuthError } from '../auth/auth.models';
import { fieldClasses, passwordFieldClasses } from './form-styles';

interface CredentialsModel {
  email: string;
  password: string;
}

/** Keeps a return URL supplied by the query string inside this application. */
function safeReturnUrl(value: unknown): string {
  // Browsers read a backslash as a forward slash.
  if (
    typeof value !== 'string' ||
    !value.startsWith('/') ||
    value.startsWith('//') ||
    value.includes('\\')
  ) {
    return '/dashboard';
  }
  return value;
}

@Component({
  selector: 'app-login',
  imports: [FormField, FormRoot, RouterLink],
  templateUrl: './login.html',
})
export class Login {
  private readonly auth = inject(AuthService);
  private readonly router = inject(Router);
  private readonly route = inject(ActivatedRoute);

  private readonly model = signal<CredentialsModel>({ email: '', password: '' });

  protected readonly credentialsForm = form(
    this.model,
    (path) => {
      required(path.email, { message: 'Enter your email address.' });
      email(path.email, { message: 'Enter a valid email address, such as name@example.com.' });
      required(path.password, { message: 'Enter your password.' });
    },
    {
      submission: { action: async () => this.signIn() },
    },
  );

  protected readonly emailField = this.credentialsForm.email;
  protected readonly passwordField = this.credentialsForm.password;
  protected readonly submitting = computed(() => this.credentialsForm().submitting());
  protected readonly failure = computed(() => this.credentialsForm().errors()[0]?.message ?? null);
  protected readonly registeredEmail = computed(() => {
    const registered = this.route.snapshot.queryParamMap.get('registered');
    return typeof registered === 'string' && registered.length > 0 ? registered : null;
  });
  /** The sign-in screen announces an expired session; every other failure belongs to the form below. */
  protected readonly sessionNotice = computed(() => {
    const failure = this.auth.error();
    return failure === null || failure.kind !== 'session-expired' ? null : failure.message;
  });
  protected readonly emailInvalid = computed(
    () => this.emailField().invalid() && this.emailField().touched(),
  );
  protected readonly emailError = computed(() => this.emailField().errors()[0]?.message ?? null);
  protected readonly emailClasses = computed(() => fieldClasses(this.emailInvalid()));
  protected readonly passwordInvalid = computed(
    () => this.passwordField().invalid() && this.passwordField().touched(),
  );
  protected readonly passwordError = computed(
    () => this.passwordField().errors()[0]?.message ?? null,
  );
  protected readonly passwordClasses = computed(() => passwordFieldClasses(this.passwordInvalid()));

  private readonly failureAlert = viewChild<ElementRef<HTMLElement>>('failureAlert');

  /** A rejected submission must land the visitor's focus on the message, not on nothing. */
  constructor() {
    effect(() => {
      if (this.failure() !== null) {
        this.failureAlert()?.nativeElement.focus();
      }
    });
  }

  /** View state for the password visibility toggle; not part of the form model. */
  protected readonly passwordVisible = signal(false);

  protected togglePasswordVisibility(): void {
    this.passwordVisible.update((visible) => !visible);
  }

  private async signIn(): Promise<TreeValidationResult> {
    const { email, password } = this.model();
    const returnUrl = safeReturnUrl(this.route.snapshot.queryParamMap.get('returnUrl'));
    try {
      await firstValueFrom(this.auth.login(email, password));
      void this.router.navigateByUrl(returnUrl);
      return undefined;
    } catch (error: unknown) {
      const failure = isAuthError(error) ? error : UNMAPPED_FAILURE;
      return [{ fieldTree: this.credentialsForm, kind: failure.kind, message: failure.message }];
    }
  }
}
