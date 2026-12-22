#ifndef FZ_UI_NATIVE_H
#define FZ_UI_NATIVE_H
#import <Foundation/Foundation.h>

// Messages for Go, malloc'd.
char *fz_ui_error(NSString *what);
char *fz_ui_exception(NSException *e);

// The body of every entry point: no exception and no autoreleased object leaves it.
#define FZ_UI_TRY  @autoreleasepool { @try {
#define FZ_UI_CATCH } @catch (NSException *e) { return fz_ui_exception(e); } } return NULL;

#endif
