package main

// With the headers of glibc 2.38 and later, C code gets variants of these
// functions that older systems do not have, such as Debian 12 and Ubuntu 22.04.
// The window does not depend on the difference (binary numbers), so these
// definitions lead back to the functions that every version has.

/*
#include <stdarg.h>

extern long plain_strtol(const char *, char **, int) __asm__("strtol");
extern unsigned long plain_strtoul(const char *, char **, int) __asm__("strtoul");
extern int plain_vsscanf(const char *, const char *, va_list) __asm__("vsscanf");

long __isoc23_strtol(const char *s, char **end, int base) { return plain_strtol(s, end, base); }
unsigned long __isoc23_strtoul(const char *s, char **end, int base) { return plain_strtoul(s, end, base); }
int __isoc23_sscanf(const char *s, const char *format, ...) {
	va_list args;
	va_start(args, format);
	int n = plain_vsscanf(s, format, args);
	va_end(args);
	return n;
}
*/
import "C"
