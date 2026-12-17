import { Component, inject } from '@angular/core';
import { RouterOutlet } from '@angular/router';

import { AuthService } from './auth/auth.service';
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
}
