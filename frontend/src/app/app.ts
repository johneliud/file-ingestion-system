import { Component, DestroyRef, effect, inject } from '@angular/core';
import { RouterOutlet } from '@angular/router';

import { AuthService } from './auth/auth.service';
import { DocumentsLiveService } from './documents/documents-live.service';
import { AppHeader } from './layout/header';
import { AppSidebar } from './layout/sidebar';
import { Notifications } from './notifications/notifications';

@Component({
  selector: 'app-root',
  imports: [Notifications, RouterOutlet, AppHeader, AppSidebar],
  templateUrl: './app.html',
})
export class App {
  protected readonly auth = inject(AuthService);
  private readonly liveUpdates = inject(DocumentsLiveService);
  private readonly destroyRef = inject(DestroyRef);

  constructor() {
    // Only a confirmed session ends the stream, never a request in flight, because a revalidation
    // that runs while the tab is hidden would otherwise drop a connection that just reopened.
    effect(() => {
      const status = this.auth.authStatus();
      if (status === 'authenticated') {
        this.liveUpdates.start();
      } else if (status === 'unauthenticated') {
        this.liveUpdates.stop();
      }
    });
    this.destroyRef.onDestroy(() => this.liveUpdates.stop());
  }
}
