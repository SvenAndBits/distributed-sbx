# The one rewrite of a Go module path to its new major, shared by
# prepare-go-major.sh, which applies it, and check-release-commit.sh, which
# expects it.
#
#   perl rewrite-module-path.pl OLD NEW [FILE...]         rewrite FILEs in place, or stdin to stdout
#   perl rewrite-module-path.pl --find OLD NEW [FILE...]  print the lines the rewrite would change
#
# Every quoted occurrence of OLD, `"OLD"` or `"OLD/...`, becomes NEW. Where NEW
# extends OLD (base to base/vN), an occurrence that already names NEW is left
# alone, so a line is rewritten once and never to base/vN/vN.
use strict;
use warnings;

my $find = @ARGV && $ARGV[0] eq '--find' ? shift @ARGV : '';
my ($old, $new) = splice @ARGV, 0, 2;
die "usage: rewrite-module-path.pl [--find] OLD NEW [FILE...]\n" unless defined $new && length $old;

my $quoted = quotemeta $old;
my $already = index($new, "$old/") == 0 ? quotemeta(substr $new, length $old) : '(?!)';
$^I = '' if @ARGV && !$find;

while (my $line = <>) {
  (my $rewritten = $line) =~ s{"$quoted(?=["/])(?!$already["/])}{"$new}g;
  if ($find) {
    print $line if $rewritten ne $line;
  } else {
    print $rewritten;
  }
}
