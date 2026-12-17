import {
  AfterViewInit,
  Component,
  ElementRef,
  computed,
  effect,
  inject,
  viewChild,
} from '@angular/core';
import { Router, RouterLink } from '@angular/router';

import { AuthService } from '../auth/auth.service';
import { DocumentUpload } from '../documents/document-upload';
import { NotificationsService } from '../notifications/notifications.service';

@Component({
  selector: 'app-dashboard',
  imports: [DocumentUpload, RouterLink],
  templateUrl: './dashboard.html',
})
export class Dashboard implements AfterViewInit {
  protected readonly auth = inject(AuthService);
  private readonly router = inject(Router);
  private readonly notifications = inject(NotificationsService);
  private readonly heading = viewChild<ElementRef<HTMLElement>>('dashboardHeading');

  protected readonly status = this.auth.authStatus;
  protected readonly identity = this.auth.currentUser;
  protected readonly failure = this.auth.error;
  protected readonly isExpired = computed(() => this.failure()?.kind === 'session-expired');

  constructor() {
    let previous = this.auth.error();
    effect(() => {
      const failure = this.auth.error();
      const arrived = failure !== previous;
      previous = failure;
      if (arrived && failure !== null) {
        // An expired session is expected drift, so it warns; every other failure is a danger.
        if (failure.kind === 'session-expired') {
          this.notifications.warning(failure.message);
        } else {
          this.notifications.danger(failure.message);
        }
      }
    });
  }

  /** A route change must move focus somewhere meaningful, or keyboard users stay on the old page. */
  ngAfterViewInit(): void {
    this.heading()?.nativeElement.focus();
  }

  protected signOut(): void {
    this.auth.logout().subscribe({
      next: () => void this.router.navigate(['/login']),
      // Failures are already recorded in the service state and announced by the notification region.
      error: () => undefined,
    });
  }
}
