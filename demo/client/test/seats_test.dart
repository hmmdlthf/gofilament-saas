import 'package:cloudly_admin/main.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  test('agent panel has one seat', () {
    final seats = seatsFor('agent');
    expect(seats, hasLength(1));
    expect(seats.single.email, 'ari@agents.test');
    expect(seats.single.label, 'Sign in as Ari Agent');
    expect(seats.single.password, 'demo');
    expect(seats.single.debugOnly, isFalse);
    expect(seats.single.submit, isTrue);
  });

  test('app panel has two seats', () {
    expect(seatsFor('app').map((s) => s.email),
        ['owner@northwind.test', 'owner@bluebird.test']);
  });

  test('the other panels have one seat each', () {
    expect(seatsFor('platform').single.email, 'admin@cloudly.test');
    expect(seatsFor('reseller').single.email, 'rae@stackshop.test');
    expect(seatsFor('distributor').single.email, 'dan@widewave.test');
  });

  test('an unknown panel has no seats', () {
    expect(seatsFor(''), isEmpty);
  });
}
