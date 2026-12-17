import { Routes } from '@angular/router';

import { authGuard, guestGuard } from './auth/guards';

export const routes: Routes = [
  { path: '', pathMatch: 'full', redirectTo: 'dashboard' },
  {
    path: 'register',
    loadComponent: () => import('./pages/register').then((m) => m.Register),
    canActivate: [guestGuard],
  },
  {
    path: 'login',
    loadComponent: () => import('./pages/login').then((m) => m.Login),
    canActivate: [guestGuard],
  },
  {
    path: 'dashboard',
    loadComponent: () => import('./pages/dashboard').then((m) => m.Dashboard),
    canActivate: [authGuard],
  },
  {
    path: 'library',
    loadComponent: () => import('./pages/document-library').then((m) => m.DocumentLibrary),
    canActivate: [authGuard],
  },
  {
    path: 'documents/:id',
    loadComponent: () =>
      import('./pages/document-details-placeholder').then((m) => m.DocumentDetailsPlaceholder),
    canActivate: [authGuard],
  },
  { path: '**', redirectTo: 'dashboard' },
];
