import { Component, ElementRef, computed, effect, inject, signal, viewChild } from '@angular/core';
import {
  FormField,
  FormRoot,
  TreeValidationResult,
  email,
  form,
  maxLength,
  minLength,
  required,
} from '@angular/forms/signals';
import { Router, RouterLink } from '@angular/router';
import { firstValueFrom } from 'rxjs';

import { AuthService } from '../auth/auth.service';
import {
  PASSWORD_MAX_LENGTH,
  PASSWORD_MIN_LENGTH,
  isAuthError,
  UNMAPPED_FAILURE,
} from '../auth/auth.models';
import { fieldClasses, passwordFieldClasses } from './form-styles';

interface RegistrationModel {
  email: string;
  password: string;
}

@Component({
  selector: 'app-register',
  imports: [FormField, FormRoot, RouterLink],
  templateUrl: './register.html',
})
export class Register {
  private readonly auth = inject(AuthService);
  private readonly router = inject(Router);

  private readonly model = signal<RegistrationModel>({ email: '', password: '' });

  protected readonly registrationForm = form(
    this.model,
    (path) => {
      required(path.email, { message: 'Enter the email address you want to use.' });
      email(path.email, { message: 'Enter a valid email address, such as name@example.com.' });
      required(path.password, { message: 'Choose a password.' });
      minLength(path.password, PASSWORD_MIN_LENGTH, {
        message: `Use at least ${PASSWORD_MIN_LENGTH} characters.`,
      });
      maxLength(path.password, PASSWORD_MAX_LENGTH, {
        message: `Use at most ${PASSWORD_MAX_LENGTH} characters.`,
      });
    },
    { submission: { action: async () => this.register() } },
  );

  protected readonly emailField = this.registrationForm.email;
  protected readonly passwordField = this.registrationForm.password;
  protected readonly passwordMinLength = PASSWORD_MIN_LENGTH;
  protected readonly passwordMaxLength = PASSWORD_MAX_LENGTH;
  protected readonly submitting = computed(() => this.registrationForm().submitting());
  protected readonly failure = computed(() => this.registrationForm().errors()[0]?.message ?? null);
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

  private async register(): Promise<TreeValidationResult> {
    const { email, password } = this.model();
    try {
      const identity = await firstValueFrom(this.auth.register(email, password));
      // The backend does not sign the user in, so registration ends on the sign-in screen.
      void this.router.navigate(['/login'], { queryParams: { registered: identity.email } });
      return undefined;
    } catch (error: unknown) {
      const failure = isAuthError(error) ? error : UNMAPPED_FAILURE;
      return [{ fieldTree: this.registrationForm, kind: failure.kind, message: failure.message }];
    }
  }
}
