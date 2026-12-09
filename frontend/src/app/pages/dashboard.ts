import { AfterViewInit, Component, ElementRef, computed, inject, viewChild } from '@angular/core';
import { Router, RouterLink } from '@angular/router';

import { AuthService } from '../auth/auth.service';

@Component({
  selector: 'app-dashboard',
  imports: [RouterLink],
  templateUrl: './dashboard.html',
})
export class Dashboard implements AfterViewInit {
  protected readonly auth = inject(AuthService);
  private readonly router = inject(Router);
  private readonly heading = viewChild<ElementRef<HTMLElement>>('dashboardHeading');

  protected readonly status = this.auth.authStatus;
  protected readonly identity = this.auth.currentUser;
  protected readonly failure = this.auth.error;
  protected readonly isExpired = computed(() => this.failure()?.kind === 'session-expired');

  /** A route change must move focus somewhere meaningful, or keyboard users stay on the old page. */
  ngAfterViewInit(): void {
    this.heading()?.nativeElement.focus();
  }

  protected signOut(): void {
    this.auth.logout().subscribe({
      next: () => void this.router.navigate(['/login']),
      // Failures are already recorded in the service state and rendered above, so nothing is handled here.
      error: () => undefined,
    });
  }
}
