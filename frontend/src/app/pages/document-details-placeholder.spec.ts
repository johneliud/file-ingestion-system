import { ComponentFixture, TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';

import { DocumentDetailsPlaceholder } from './document-details-placeholder';

describe('DocumentDetailsPlaceholder', () => {
  let fixture: ComponentFixture<DocumentDetailsPlaceholder>;

  beforeEach(async () => {
    await TestBed.configureTestingModule({
      imports: [DocumentDetailsPlaceholder],
      providers: [provideRouter([])],
    }).compileComponents();

    fixture = TestBed.createComponent(DocumentDetailsPlaceholder);
    fixture.detectChanges();
  });

  it('explains that details are not yet available and links back to the library', () => {
    expect(fixture.nativeElement.textContent).toContain('Document details are not yet available.');
    expect(fixture.nativeElement.querySelector('a[href="/library"]')).not.toBeNull();
  });

  it('moves focus to the heading', () => {
    expect(document.activeElement?.id).toBe('details-heading');
  });
});
