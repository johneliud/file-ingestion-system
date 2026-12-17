import { provideHttpClientTesting } from '@angular/common/http/testing';
import { Component } from '@angular/core';
import { TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';

import { installFakeBroadcastChannel } from '../auth/broadcast-channel.fake';
import { AppHeader } from './header';

@Component({
  selector: 'app-header-host',
  imports: [AppHeader],
  template: `<app-header><button type="button">Extra action</button></app-header>`,
})
class HeaderHost {}

describe('AppHeader', () => {
  beforeEach(async () => {
    installFakeBroadcastChannel();
    await TestBed.configureTestingModule({
      imports: [HeaderHost],
      providers: [provideRouter([]), provideHttpClientTesting()],
    }).compileComponents();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('renders the brand link to the dashboard and no navigation of its own', () => {
    const fixture = TestBed.createComponent(HeaderHost);
    fixture.detectChanges();

    const element = fixture.nativeElement as HTMLElement;
    const brand = element.querySelector('header a[routerLink="/dashboard"]');
    expect(brand?.getAttribute('aria-label')).toBe('File Ingestion System home');
    expect(element.querySelector('header nav')).toBeNull();
    expect(element.querySelector('header ul')).toBeNull();
  });

  it('projects trailing content so screens can extend the header row', () => {
    const fixture = TestBed.createComponent(HeaderHost);
    fixture.detectChanges();

    const projected = (fixture.nativeElement as HTMLElement).querySelector('header button');
    expect(projected?.textContent).toContain('Extra action');
  });
});
